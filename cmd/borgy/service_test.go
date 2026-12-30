package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/job"
)

func TestPublish(t *testing.T) {
	for text, want := range map[string]job.Publish{
		"8080":                {Port: 8080, To: 8080},
		"80:8080":             {Port: 80, To: 8080},
		"127.0.0.1:80:8080":   {Address: "127.0.0.1", Port: 80, To: 8080},
		"127.0.0.1:8080:8080": {Address: "127.0.0.1", Port: 8080, To: 8080},
		"[::1]:80:8080":       {Address: "::1", Port: 80, To: 8080},
	} {
		if got, err := publish(text); err != nil || got != want {
			t.Errorf("%s: got %+v, %v", text, got, err)
		} else if back := published(got); back != text {
			t.Errorf("%s: shown as %s", text, back)
		}
	}
	for _, text := range []string{"", "a", ":80", "80:", "127.0.0.1:80", ":80:80", "a:80:b", "::1:80:80"} {
		if got, err := publish(text); err == nil {
			t.Errorf("%s: got %+v", text, got)
		}
	}
}

type handler http.HandlerFunc

func (h handler) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	h(w, r)
	return w.Result(), nil
}

// A job that the leader forgot meanwhile doesn't end what follows its service.
func TestFollowForgotten(t *testing.T) {
	id, next := job.NewID(), job.NewID()
	c := api.NewClientOn(handler(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/services/web" {
			w.Write([]byte(`{"job":{"id":"` + next + `"}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":"no such job"}`))
	}))
	if got, err := followUntilNext(t.Context(), c, "web", id); err != nil || got != next {
		t.Errorf("got %q, %v", got, err)
	}
}
