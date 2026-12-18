package main

import (
	"context"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	kt "k8s.io/client-go/testing"
)

func TestWatchRecovery(t *testing.T) {
	for _, resource := range []string{"nodes", "pods"} {
		t.Run(resource, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				client := fake.NewClientset(makeNode("n1", true), makePod("ns", "p", "n1", corev1.PodRunning, false))
				initial := watch.NewRaceFreeFake()
				recovered := watch.NewRaceFreeFake()
				var attempts atomic.Int32
				var online atomic.Bool
				client.PrependWatchReactor(resource, func(kt.Action) (bool, watch.Interface, error) {
					if attempts.Add(1) == 1 {
						return true, initial, nil
					}
					if !online.Load() {
						return true, nil, syscall.ECONNREFUSED
					}
					return true, recovered, nil
				})
				store, err := NewStore(ctx, client)
				if err != nil {
					t.Fatal(err)
				}
				syncCtx, stop := context.WithTimeout(ctx, 5*time.Second)
				defer stop()
				if err := store.WaitForSync(syncCtx); err != nil {
					t.Fatal(err)
				}
				snapshot := func() *Snapshot {
					t.Helper()
					synctest.Wait()
					snap, err := store.Snapshot("test")
					if err != nil {
						t.Fatal(err)
					}
					return snap
				}
				time.Sleep(2 * time.Second)
				if snapshot().StaleSince != nil {
					t.Fatal("healthy watches reported stale")
				}
				initial.Stop()
				first := snapshot().StaleSince
				if first == nil {
					t.Fatal("watch reconnect refused without a stale warning")
				}
				time.Sleep(90 * time.Second)
				snap := snapshot()
				if attempts.Load() < 3 || snap.StaleSince == nil || !snap.StaleSince.Equal(*first) {
					t.Fatalf("lost outage across %d attempts: %v, want %v", attempts.Load(), snap.StaleSince, first)
				}
				online.Store(true)
				time.Sleep(65 * time.Second)
				if snapshot().StaleSince != nil {
					t.Fatal("reconnecting the failed watch should clear the warning")
				}
				if resource == "nodes" {
					recovered.Delete(makeNode("n1", true))
					snap := snapshot()
					if len(snap.Nodes) != 0 || !podByName(t, snap, "p").Stale {
						t.Fatal("pod must remain visible and stale after its node disappears")
					}
				} else {
					recovered.Delete(makePod("ns", "p", "n1", corev1.PodRunning, false))
					if pods := snapshot().Pods; pods == nil || len(pods) != 0 {
						t.Fatal("deleting the last pod should leave an empty array")
					}
				}
			})
		})
	}
}

func TestOverlappingFailuresAndStreamingList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Store{offline: make(map[string]streamFailure)}
		s.disconnected("nodes", "watch", syscall.ECONNREFUSED)
		first := s.staleSince()
		time.Sleep(time.Minute)
		s.disconnected("pods", "watch", syscall.ECONNREFUSED)
		s.connected("nodes")
		initial := watch.NewRaceFreeFake()
		stream := s.trackWatch("pods", initial, true)
		defer stream.Stop()
		initial.Add(makePod("ns", "p", "n", corev1.PodRunning, false))
		<-stream.ResultChan()
		if since := s.staleSince(); since == nil || !since.Equal(*first) {
			t.Fatal("a partial initial list must not clear or restart the warning")
		}
		bookmark := &corev1.Pod{}
		bookmark.Annotations = map[string]string{metav1.InitialEventsAnnotationKey: "true"}
		initial.Action(watch.Bookmark, bookmark)
		<-stream.ResultChan()
		if s.staleSince() != nil {
			t.Fatal("both streams recovered but warning remains")
		}
		initial.Error(&metav1.Status{Code: 410})
		<-stream.ResultChan()
		if s.staleSince() == nil {
			t.Fatal("in-stream error did not mark snapshot stale")
		}
	})
}
