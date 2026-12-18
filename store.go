package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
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
	started     bool
	offline     map[string]streamFailure
	streakStart time.Time // first loss until both streams are back
}

type streamFailure struct {
	verb         string
	err          error
	denialLogged bool
}

func (f streamFailure) accessError(resource string) error {
	switch {
	case apierrors.IsForbidden(f.err):
		// Kubernetes puts the user in the status message, not a separate
		// field. Keep only the quoted identity from the standard denial.
		var identity string
		var status apierrors.APIStatus
		if errors.As(f.err, &status) {
			_, rest, _ := strings.Cut(status.Status().Message, "User ")
			quoted, err := strconv.QuotedPrefix(rest)
			if err == nil && strings.HasPrefix(quoted, `"`) && strings.HasPrefix(rest[len(quoted):], " cannot ") {
				user, _ := strconv.Unquote(quoted)
				identity = fmt.Sprintf(" for user %q", user)
			}
		}
		return fmt.Errorf("forbidden to %s %s%s — check cluster-wide RBAC for list and watch on nodes and pods", f.verb, resource, identity)
	case apierrors.IsUnauthorized(f.err):
		return fmt.Errorf("unauthorized to %s %s — check kubeconfig credentials", f.verb, resource)
	}
	return nil
}

func NewStore(ctx context.Context, client kubernetes.Interface) (*Store, error) {
	// A completed list alone does not prove that the watch is allowed.
	s := &Store{offline: map[string]streamFailure{"nodes": {}, "pods": {}}}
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
			items, err := list(ctx, opts)
			if err != nil {
				s.disconnected(resource, "list", err)
			}
			return items, err
		},
		WatchFuncWithContext: func(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
			w, err := open(ctx, opts)
			if err != nil {
				s.disconnected(resource, "watch", err)
				return nil, err
			}
			initial := opts.SendInitialEvents != nil && *opts.SendInitialEvents
			return s.trackWatch(resource, w, initial), nil
		},
	}
	inf := cache.NewSharedIndexInformer(cache.ToListWatcherWithWatchListSemantics(lw, client), obj, 0, nil)
	err := inf.SetWatchErrorHandler(func(_ *cache.Reflector, err error) {
		s.disconnected(resource, "", err)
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
					s.disconnected(resource, "watch", nil)
					return
				}
				if event.Type == watch.Error {
					s.disconnected(resource, "watch", apierrors.FromObject(event.Object))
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

// WaitForSync requires both initial caches and both live watches. Only
// inspect local state here. Client-go owns retries and watch-list fallback.
func (s *Store) WaitForSync(ctx context.Context) error {
	err := wait.PollUntilContextCancel(ctx, 100*time.Millisecond, true, func(context.Context) (bool, error) {
		ready := true
		for _, synced := range s.synced {
			if !synced() {
				ready = false
				break
			}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		for resource, failure := range s.offline {
			if err := failure.accessError(resource); err != nil {
				return false, err
			}
		}
		if !ready || len(s.offline) != 0 {
			return false, nil
		}
		s.started = true
		return true, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for resource, failure := range s.offline {
		if failure.err == nil {
			continue
		}
		// Show the transport cause without the full Kubernetes request URL.
		var requestErr *url.Error
		if errors.As(failure.err, &requestErr) {
			failure.err = requestErr.Err
		}
		return fmt.Errorf("syncing cluster state: %w — check API server connectivity (%s %s: %v)", err, failure.verb, resource, failure.err)
	}
	return fmt.Errorf("syncing cluster state: %w — check API server connectivity and cluster-wide list/watch access to nodes and pods", err)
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

func (s *Store) disconnected(resource, verb string, err error) {
	s.mu.Lock()
	failure := s.offline[resource]
	if s.streakStart.IsZero() {
		s.streakStart = time.Now()
	}
	// A reflector callback may repeat a request error without its verb.
	if verb == "" {
		if failure.err != nil {
			s.mu.Unlock()
			return
		}
		verb = "watch"
	}
	failure.verb, failure.err = verb, err
	// WaitForSync reports startup errors. Afterwards report each denial
	// once, even when retries alternate between list and watch failures.
	var denial error
	if s.started && !failure.denialLogged {
		denial = failure.accessError(resource)
		failure.denialLogged = denial != nil
	}
	s.offline[resource] = failure
	s.mu.Unlock()
	if denial != nil {
		log.Printf("kutopo: %v — retrying", denial)
	}
}

func (s *Store) connected(resource string) {
	s.mu.Lock()
	report := s.offline[resource].denialLogged
	delete(s.offline, resource)
	if len(s.offline) == 0 {
		s.streakStart = time.Time{}
	}
	s.mu.Unlock()
	if report {
		log.Printf("kutopo: %s watch recovered", resource)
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
