package netx

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTransportRoutes(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://upstream.example/v1/chat/completions", nil)

	if tr := Transport("", time.Second); tr.Proxy == nil || tr.ResponseHeaderTimeout != time.Second {
		t.Fatalf("env transport = %+v", tr)
	}
	if tr := Transport("direct", 0); tr.Proxy != nil {
		t.Fatal("direct transport must have no proxy")
	}
	for _, route := range []string{"http://127.0.0.1:7890", "socks5://127.0.0.1:1080", "https://proxy.example:8443"} {
		tr := Transport(route, 0)
		if tr.Proxy == nil {
			t.Fatalf("route %q: nil proxy func", route)
		}
		u, err := tr.Proxy(req)
		if err != nil || u == nil || u.String() != route {
			t.Fatalf("route %q: proxy = %v, err = %v", route, u, err)
		}
	}
}
