package edge

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/example/ginnel/internal/mux"
)

type named string

func (named) ServeHTTP(http.ResponseWriter, *http.Request) {}

func sessions(t *testing.T) (agent, server *mux.Session) {
	near, far := net.Pipe()
	agent, server = mux.Client(near, mux.Config{}), mux.Server(far, mux.Config{})
	t.Cleanup(func() { agent.Close(); server.Close() })
	return agent, server
}

func TestRequestsWaitForALostAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRegistry(20 * time.Second)
		agent, server := sessions(t)
		if err := r.join("shop", "laptop", "i", server, named("first")); err != nil {
			t.Fatal(err)
		}
		agent.Close()
		synctest.Wait()

		time.AfterFunc(5*time.Second, func() {
			_, server := sessions(t)
			if err := r.join("shop", "laptop", "i", server, named("second")); err != nil {
				t.Error(err)
			}
		})
		start := time.Now()
		h, err := r.route(t.Context(), "shop")
		if h != named("second") || err != nil {
			t.Errorf("got %v, %v", h, err)
		}
		if waited := time.Since(start); waited != 5*time.Second {
			t.Errorf("waited %v", waited)
		}
		time.Sleep(time.Minute) // the old timer must not end the new tunnel
		if _, err := r.route(t.Context(), "shop"); err != nil {
			t.Error(err)
		}
	})
}

func TestLostAgentIsGivenUpOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRegistry(20 * time.Second)
		agent, server := sessions(t)
		r.join("shop", "laptop", "i", server, named("first"))
		agent.Close()
		synctest.Wait()

		start := time.Now()
		if _, err := r.route(t.Context(), "shop"); !errors.Is(err, errAway) {
			t.Errorf("got %v", err)
		}
		if waited := time.Since(start); waited != 20*time.Second {
			t.Errorf("waited %v", waited)
		}
		if _, err := r.route(t.Context(), "shop"); !errors.Is(err, errNoTunnel) {
			t.Errorf("afterwards: %v", err)
		}
	})
}

func TestWaitingVisitorLeaves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRegistry(20 * time.Second)
		agent, server := sessions(t)
		r.join("shop", "laptop", "i", server, named("first"))
		agent.Close()
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := r.route(ctx, "shop"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v", err)
		}
		if n := r.tunnels["shop"].waiting; n != 0 {
			t.Errorf("%d requests still count as waiting", n)
		}
	})
}

func TestAgentThatSaysGoodbyeIsGoneAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRegistry(20 * time.Second)
		agent, server := sessions(t)
		r.join("shop", "laptop", "i", server, named("first"))
		go agent.Shutdown(t.Context())
		synctest.Wait()
		start := time.Now()
		if _, err := r.route(t.Context(), "shop"); !errors.Is(err, errNoTunnel) || time.Since(start) != 0 {
			t.Errorf("got %v after %v", err, time.Since(start))
		}
	})
}

func TestWhoMayTakeAName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRegistry(20 * time.Second)
		agent, server := sessions(t)
		r.join("shop", "laptop", "i", server, named("first"))

		check := func(when, owner, instance string, want bool) {
			t.Helper()
			if got := r.available("shop", owner, instance); got != want {
				t.Errorf("%s, %s/%s: got %v", when, owner, instance, got)
			}
		}
		check("online", "laptop", "i", true) // its old connection is dead, it just isn't noticed yet
		check("online", "laptop", "other", false)
		check("online", "desktop", "i", false)
		agent.Close()
		synctest.Wait()
		check("away", "laptop", "other", true) // the agent was restarted
		check("away", "desktop", "i", false)
		time.Sleep(21 * time.Second)
		check("gone", "desktop", "i", true)
	})
}

func TestReturningAgentReplacesItsOldConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRegistry(20 * time.Second)
		_, old := sessions(t)
		_, new := sessions(t)
		r.join("shop", "laptop", "i", old, named("first"))
		r.join("shop", "laptop", "i", new, named("second"))
		synctest.Wait()
		if old.Err() == nil {
			t.Error("the old connection is still open")
		}
		if h, err := r.route(t.Context(), "shop"); h != named("second") || err != nil {
			t.Errorf("got %v, %v", h, err)
		}
	})
}
