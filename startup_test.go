package main

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	kt "k8s.io/client-go/testing"
)

func TestStartupAccessDenied(t *testing.T) {
	for _, tt := range []struct {
		verb, resource string
		err            error
		hint           string
	}{
		{"list", "nodes", apierrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, "", errors.New("denied")), "RBAC"},
		{"watch", "pods", apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", errors.New("denied")), "RBAC"},
		{"list", "pods", apierrors.NewUnauthorized("denied"), "credentials"},
	} {
		t.Run(tt.verb+"_"+tt.resource, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client := fake.NewClientset()
				if tt.verb == "list" {
					client.PrependReactor("list", tt.resource, func(kt.Action) (bool, runtime.Object, error) {
						return true, nil, tt.err
					})
				} else {
					client.PrependWatchReactor(tt.resource, func(kt.Action) (bool, watch.Interface, error) {
						return true, nil, tt.err
					})
				}
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				store, err := NewStore(ctx, client)
				if err != nil {
					t.Fatal(err)
				}
				err = store.WaitForSync(ctx)
				if ctx.Err() != nil || err == nil || !strings.Contains(err.Error(), tt.verb+" "+tt.resource) || !strings.Contains(err.Error(), tt.hint) {
					t.Fatalf("want prompt %s %s failure with %s hint, got %v (context %v)", tt.verb, tt.resource, tt.hint, err, ctx.Err())
				}
			})
		})
	}
}

func TestStartupUnreachable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := fake.NewClientset()
		client.PrependReactor("list", "pods", func(kt.Action) (bool, runtime.Object, error) {
			return true, nil, &url.Error{Op: "Get", URL: "https://example.invalid/api?watch=true", Err: syscall.ECONNREFUSED}
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		store, err := NewStore(ctx, client)
		if err != nil {
			t.Fatal(err)
		}
		deadline, stop := context.WithTimeout(ctx, 30*time.Second)
		defer stop()
		err = store.WaitForSync(deadline)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want timeout, got %v", err)
		}
		msg := err.Error()
		if !strings.Contains(msg, "list pods") || !strings.Contains(msg, "connection refused") || strings.Contains(msg, "example.invalid") {
			t.Fatalf("want failing request and cause without the URL, got %v", err)
		}
	})
}

func TestStartupWaitsForWatchRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := fake.NewClientset()
		// Even with a synced list the console must wait for the watch.
		var online atomic.Bool
		client.PrependWatchReactor("nodes", func(kt.Action) (bool, watch.Interface, error) {
			if online.Load() {
				return true, watch.NewRaceFreeFake(), nil
			}
			return true, nil, syscall.ECONNREFUSED
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		store, err := NewStore(ctx, client)
		if err != nil {
			t.Fatal(err)
		}
		deadline, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		if err := store.WaitForSync(deadline); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want watch timeout, got %v", err)
		}
		online.Store(true)
		retry, stopRetry := context.WithTimeout(ctx, 30*time.Second)
		defer stopRetry()
		if err := store.WaitForSync(retry); err != nil {
			t.Fatal(err)
		}
		if store.staleSince() != nil {
			t.Fatal("recovered watch still marked stale")
		}
	})
}
