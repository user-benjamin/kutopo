package main

import (
	"context"
	"fmt"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
)

// Store is a watch-based in-memory mirror of the cluster's nodes and pods.
// Snapshot reads both informer caches without making any API requests.
type Store struct {
	nodeLister corelisters.NodeLister
	podLister  corelisters.PodLister
	synced     []cache.InformerSynced

	mu          sync.Mutex
	offline     map[string]bool
	streakStart time.Time // first loss until both streams are back
	lastErrMsg  string
}

func NewStore(ctx context.Context, client kubernetes.Interface) (*Store, error) {
	s := &Store{offline: make(map[string]bool)}
	nodes := client.CoreV1().Nodes()
	pods := client.CoreV1().Pods(metav1.NamespaceAll)
	nodeInformer, err := trackedInformer(s, client, "nodes", &corev1.Node{}, nodes.List, nodes.Watch)
	if err != nil {
		return nil, err
	}
	podInformer, err := trackedInformer(s, client, "pods", &corev1.Pod{}, pods.List, pods.Watch)
	if err != nil {
		return nil, err
	}
	s.nodeLister = corelisters.NewNodeLister(nodeInformer.GetIndexer())
	s.podLister = corelisters.NewPodLister(podInformer.GetIndexer())
	s.synced = []cache.InformerSynced{nodeInformer.HasSynced, podInformer.HasSynced}
	go nodeInformer.RunWithContext(ctx)
	go podInformer.RunWithContext(ctx)
	return s, nil
}

// The reflector retries some failures (including connection refused) without
// calling its error handler. Observe watch requests and stream lifetimes at
// the ListWatch boundary, leaving retry and resource versions to client-go.
func trackedInformer[T runtime.Object](s *Store, client kubernetes.Interface, resource string, obj runtime.Object,
	list func(context.Context, metav1.ListOptions) (T, error), open cache.WatchFuncWithContext,
) (cache.SharedIndexInformer, error) {
	lw := &cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, opts metav1.ListOptions) (runtime.Object, error) {
			return list(ctx, opts)
		},
		WatchFuncWithContext: func(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
			w, err := open(ctx, opts)
			if err != nil {
				s.disconnected(resource, err)
				return nil, err
			}
			initial := opts.SendInitialEvents != nil && *opts.SendInitialEvents
			return s.trackWatch(resource, w, initial), nil
		},
	}
	inf := cache.NewSharedIndexInformer(cache.ToListWatcherWithWatchListSemantics(lw, client), obj, 0, nil)
	err := inf.SetWatchErrorHandler(func(_ *cache.Reflector, err error) {
		s.disconnected(resource, err)
	})
	return inf, err
}

// A resumed watch can be idle indefinitely. A streaming list, however,
// must finish sending its initial objects before we report recovery.
func (s *Store) trackWatch(resource string, w watch.Interface, initial bool) watch.Interface {
	if !initial {
		s.connected(resource)
	}
	events := make(chan watch.Event)
	proxy := watch.NewProxyWatcher(events)
	go func() {
		defer close(events)
		defer w.Stop()
		for {
			select {
			case <-proxy.StopChan():
				return
			case event, ok := <-w.ResultChan():
				if !ok {
					s.disconnected(resource, nil)
					return
				}
				if event.Type == watch.Error {
					s.disconnected(resource, nil)
				}
				if initial && event.Type == watch.Bookmark {
					if m, err := meta.Accessor(event.Object); err == nil && m.GetAnnotations()[metav1.InitialEventsAnnotationKey] == "true" {
						initial = false
						s.connected(resource)
					}
				}
				select {
				case events <- event:
				case <-proxy.StopChan():
					return
				}
				if event.Type == watch.Error {
					return
				}
			}
		}
	}()
	return proxy
}

// WaitForSync blocks until both caches hold a complete initial List, or the
// context expires. A sync that never completes is almost always RBAC or
// connectivity, so the error says so — with the watch's own words if we have
// them.
func (s *Store) WaitForSync(ctx context.Context) error {
	if !cache.WaitForCacheSync(ctx.Done(), s.synced...) {
		s.mu.Lock()
		msg := s.lastErrMsg
		s.mu.Unlock()
		if msg != "" {
			return fmt.Errorf("timed out syncing cluster state (last watch error: %s)", msg)
		}
		return fmt.Errorf("timed out syncing cluster state — check connectivity and RBAC (list/watch on nodes and pods)")
	}
	return nil
}

func (s *Store) Snapshot(kubeContext string) (*Snapshot, error) {
	nodes, err := s.nodeLister.List(labels.Everything())
	if err != nil {
		return nil, err
	}
	pods, err := s.podLister.List(labels.Everything())
	if err != nil {
		return nil, err
	}
	return assembleSnapshot(kubeContext, nodes, pods, s.staleSince()), nil
}

func (s *Store) disconnected(resource string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.offline) == 0 {
		s.streakStart = time.Now()
	}
	s.offline[resource] = true
	if err != nil {
		s.lastErrMsg = fmt.Sprintf("%s: %v", resource, err)
	}
}

func (s *Store) connected(resource string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.offline, resource)
	if len(s.offline) == 0 {
		s.streakStart = time.Time{}
		s.lastErrMsg = ""
	}
}

func (s *Store) staleSince() *time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.streakStart.IsZero() {
		return nil
	}
	t := s.streakStart
	return &t
}
