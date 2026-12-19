package main

import (
	"bytes"
	"context"
	"errors"
	"log"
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

const testReader = "system:serviceaccount:qa:reader"

func forbiddenPods() error {
	return apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "",
		errors.New(`User "`+testReader+`" cannot watch resource "pods" at the cluster scope`))
}

func TestStartupAccessDenied(t *testing.T) {
	for _, tt := range []struct {
		verb, resource string
		err            error
		hint           string
	}{
		{"list", "nodes", apierrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, "", errors.New("denied")), "RBAC"},
		{"watch", "pods", forbiddenPods(), "RBAC"},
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
				if tt.verb == "watch" && err != nil && !strings.Contains(err.Error(), testReader) {
					t.Fatalf("missing API server identity in %v", err)
				}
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

func TestForbiddenMessageWithoutStandardUser(t *testing.T) {
	for _, detail := range []string{"private detail", `User "broken cannot list nodes`, `User "reader" private detail`} {
		failure := streamFailure{verb: "list", err: apierrors.NewForbidden(
			schema.GroupResource{Resource: "nodes"}, "", errors.New(detail))}
		msg := failure.accessError("nodes").Error()
		if !strings.Contains(msg, "forbidden to list nodes") || strings.Contains(msg, detail) || strings.Contains(msg, "for user") {
			t.Fatalf("expected a generic denial, got %q", msg)
		}
	}
}

func TestAccessLogsAfterStartup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		defer log.SetOutput(log.Writer())
		log.SetOutput(&logs)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		store, err := NewStore(ctx, fake.NewClientset())
		if err != nil {
			t.Fatal(err)
		}
		deadline, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		if err := store.WaitForSync(deadline); err != nil {
			t.Fatal(err)
		}

		for i := 0; i < 2; i++ {
			logs.Reset()
			store.disconnected("pods", "watch", nil)
			for range 3 {
				store.disconnected("pods", "watch", forbiddenPods())
				store.disconnected("pods", "", forbiddenPods())
				store.disconnected("pods", "list", syscall.ECONNREFUSED)
			}
			store.disconnected("nodes", "list", apierrors.NewUnauthorized("private server detail"))
			store.connected("pods")
			store.connected("pods")
			if store.staleSince() == nil || strings.Contains(logs.String(), "nodes watch recovered") {
				t.Fatal("pod recovery cleared the node outage")
			}
			store.connected("nodes")
			for _, want := range []string{"forbidden to watch pods", testReader, "unauthorized to list nodes", "pods watch recovered", "nodes watch recovered"} {
				if strings.Count(logs.String(), want) != 1 {
					t.Fatalf("want one %q per outage, got %q", want, logs.String())
				}
			}
			if strings.Contains(logs.String(), "private server detail") {
				t.Fatal("logged raw authentication error")
			}
		}
	})
}
