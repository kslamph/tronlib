package eventtool

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
)

const testAPIKey = "test-key"

// keyRecorder records the API key header seen on each request, by path.
type keyRecorder struct {
	mu   sync.Mutex
	seen []string
}

func (k *keyRecorder) record(r *http.Request) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.seen = append(k.seen, r.URL.Path+"="+r.Header.Get("TRON-PRO-API-KEY"))
}

// redirectServer redirects each path in hops and answers any other path with
// an empty ranking page.
func redirectServer(t *testing.T, rec *keyRecorder, hops map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if to, ok := hops[r.URL.Path]; ok {
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFetchTopDropsKeyOnCrossOriginRedirect(t *testing.T) {
	t.Setenv("TRONSCAN_API_KEY", testAPIKey)
	for name, hc := range map[string]*http.Client{"nil client": nil, "caller client": {}} {
		t.Run(name, func(t *testing.T) {
			var first, other keyRecorder
			b := redirectServer(t, &other, map[string]string{"/one": "/two"})
			a := redirectServer(t, &first, map[string]string{"/start": b.URL + "/one"})
			if _, err := FetchTop(context.Background(), hc, a.URL+"/start", 1); err != nil {
				t.Fatal(err)
			}
			if want := []string{"/start=" + testAPIKey}; !reflect.DeepEqual(first.seen, want) {
				t.Errorf("origin saw %v, want %v", first.seen, want)
			}
			if want := []string{"/one=", "/two="}; !reflect.DeepEqual(other.seen, want) {
				t.Errorf("other origin saw %v, want %v", other.seen, want)
			}
			if hc != nil && hc.CheckRedirect != nil {
				t.Error("caller's client was mutated")
			}
		})
	}
}

func TestFetchTopKeepsKeyOnSameOriginRedirect(t *testing.T) {
	t.Setenv("TRONSCAN_API_KEY", testAPIKey)
	var rec keyRecorder
	a := redirectServer(t, &rec, map[string]string{"/start": "/next"})
	if _, err := FetchTop(context.Background(), a.Client(), a.URL+"/start", 1); err != nil {
		t.Fatal(err)
	}
	if want := []string{"/start=" + testAPIKey, "/next=" + testAPIKey}; !reflect.DeepEqual(rec.seen, want) {
		t.Errorf("saw %v, want %v", rec.seen, want)
	}
}

func TestFetchTopHonoursCallerCheckRedirect(t *testing.T) {
	t.Setenv("TRONSCAN_API_KEY", testAPIKey)
	var first, other keyRecorder
	b := redirectServer(t, &other, nil)
	a := redirectServer(t, &first, map[string]string{"/start": b.URL + "/one"})

	// A hook that re-adds the key must not get it across origins.
	calls := 0
	hc := &http.Client{CheckRedirect: func(req *http.Request, _ []*http.Request) error {
		calls++
		req.Header.Set("TRON-PRO-API-KEY", testAPIKey)
		return nil
	}}
	if _, err := FetchTop(context.Background(), hc, a.URL+"/start", 1); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("caller hook ran %d times, want 1", calls)
	}
	if want := []string{"/one="}; !reflect.DeepEqual(other.seen, want) {
		t.Errorf("other origin saw %v, want %v", other.seen, want)
	}

	sentinel := errors.New("no redirects")
	hc = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return sentinel }}
	if _, err := FetchTop(context.Background(), hc, a.URL+"/start", 1); !errors.Is(err, sentinel) {
		t.Errorf("err = %v, want the caller hook's error", err)
	}
}

func TestFetchTopKeepsDefaultRedirectLimit(t *testing.T) {
	var rec keyRecorder
	a := redirectServer(t, &rec, map[string]string{"/loop": "/loop"})
	if _, err := FetchTop(context.Background(), a.Client(), a.URL+"/loop", 1); err == nil {
		t.Fatal("want an error from a redirect loop")
	}
	if len(rec.seen) != 10 {
		t.Errorf("requests = %d, want 10", len(rec.seen))
	}
}
