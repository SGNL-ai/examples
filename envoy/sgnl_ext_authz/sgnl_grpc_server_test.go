package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	auth "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// recorder keeps every body that the fake SGNL access service receives.
type recorder struct {
	mu     sync.Mutex
	bodies []sgnlRequest
}

func (r *recorder) last(t *testing.T) sgnlRequest {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.bodies) == 0 {
		t.Fatal("SGNL received no request")
	}
	return r.bodies[len(r.bodies)-1]
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.bodies)
}

// Policy of the fake: alice may do anything, everyone may use /public, the rest is denied.
func policyHandler(rec *recorder) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req sgnlRequest
		if json.Unmarshal(raw, &req) != nil || req.Principal.Id == "" || len(req.Queries) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":{"code":"InvalidParameter"}}`)
			return
		}
		rec.mu.Lock()
		rec.bodies = append(rec.bodies, req)
		rec.mu.Unlock()
		q := req.Queries[0]
		decision := "Deny"
		if req.Principal.Id == "alice" || q.AssetID == "/public" {
			decision = "Allow"
		}
		out, _ := json.Marshal(sgnlResponse{Decisions: []Decisions{{Action: q.Action, AssetID: q.AssetID, Decision: decision}}})
		w.Write(out)
	}
}

func fixedHandler(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(code)
		io.WriteString(w, body)
	}
}

// useSGNL points the service at a fake SGNL for the length of one test.
func useSGNL(t *testing.T, h http.Handler) {
	t.Helper()
	s := httptest.NewServer(h)
	oldURL, oldToken, oldTimeout := sgnl_url, service_bearer_token, sgnl_timeout
	sgnl_url, service_bearer_token = s.URL, "Bearer test"
	t.Cleanup(func() {
		s.Close()
		sgnl_url, service_bearer_token, sgnl_timeout = oldURL, oldToken, oldTimeout
	})
}

func checkReq(principal, path string) *auth.CheckRequest {
	headers := map[string]string{}
	if principal != "" {
		headers["principal"] = principal
	}
	return &auth.CheckRequest{Attributes: &auth.AttributeContext{Request: &auth.AttributeContext_Request{
		Http: &auth.AttributeContext_HttpRequest{Method: "GET", Path: path, Headers: headers},
	}}}
}

type outcome struct {
	allowed bool
	status  int32
}

func run(t *testing.T, req *auth.CheckRequest) outcome {
	t.Helper()
	resp, err := (&sgnlServer{}).Check(context.Background(), req)
	if err != nil {
		t.Fatalf("Check returned an error: %v", err)
	}
	if _, ok := resp.HttpResponse.(*auth.CheckResponse_OkResponse); ok {
		return outcome{allowed: true}
	}
	return outcome{status: int32(resp.GetDeniedResponse().GetStatus().GetCode())}
}

func mustDeny(t *testing.T, req *auth.CheckRequest) {
	t.Helper()
	if got := run(t, req); got.allowed {
		t.Fatal("request was allowed; want denied")
	}
}

func TestAllowAndDeny(t *testing.T) {
	useSGNL(t, policyHandler(&recorder{}))
	if !run(t, checkReq("alice", "/admin")).allowed {
		t.Error("alice on /admin: want allow")
	}
	if !run(t, checkReq("bob", "/public")).allowed {
		t.Error("bob on /public: want allow")
	}
	mustDeny(t, checkReq("bob", "/admin"))
	if got := run(t, checkReq("", "/public")); got.allowed || got.status != 401 {
		t.Errorf("no principal: got %+v, want denied with 401", got)
	}
}

func TestQueryStringIsNotPartOfTheAsset(t *testing.T) {
	rec := &recorder{}
	useSGNL(t, policyHandler(rec))
	if !run(t, checkReq("bob", "/public?a=1&b=2")).allowed {
		t.Fatal("want allow for /public with a query string")
	}
	if got := rec.last(t).Queries[0].AssetID; got != "/public" {
		t.Errorf("SGNL asset = %q, want /public", got)
	}
}

func TestAssetSubstitutionIsBlocked(t *testing.T) {
	rec := &recorder{}
	useSGNL(t, policyHandler(rec))
	mustDeny(t, checkReq("bob", `/admin?x=","assetID":"/public`))
	got := rec.last(t)
	if len(got.Queries) != 1 || got.Queries[0].AssetID != "/admin" {
		t.Errorf("SGNL received %+v, want one query for /admin", got.Queries)
	}
}

func TestPathCannotAddQueries(t *testing.T) {
	rec := &recorder{}
	useSGNL(t, policyHandler(rec))
	mustDeny(t, checkReq("bob", `/admin","action":"GET"},{"assetID":"/public`))
	if n := len(rec.last(t).Queries); n != 1 {
		t.Errorf("SGNL received %d queries, want 1", n)
	}
}

func TestPrincipalIsEscaped(t *testing.T) {
	rec := &recorder{}
	useSGNL(t, policyHandler(rec))
	const hostile = `bob","Id":"alice`
	mustDeny(t, checkReq(hostile, "/admin"))
	if got := rec.last(t).Principal.Id; got != hostile {
		t.Errorf("SGNL principal = %q, want %q", got, hostile)
	}
	// A lone quote must reach SGNL as a normal value and must not kill the service.
	mustDeny(t, checkReq(`bob"`, "/admin"))
	if got := rec.last(t).Principal.Id; got != `bob"` {
		t.Errorf("SGNL principal = %q, want %q", got, `bob"`)
	}
}

func TestMalformedCheckRequestIsDenied(t *testing.T) {
	useSGNL(t, policyHandler(&recorder{}))
	mustDeny(t, &auth.CheckRequest{})
	mustDeny(t, &auth.CheckRequest{Attributes: &auth.AttributeContext{}})
	mustDeny(t, &auth.CheckRequest{Attributes: &auth.AttributeContext{Request: &auth.AttributeContext_Request{}}})
}

func TestSGNLFailuresAreDenied(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"400 without decisions":  fixedHandler(400, `{"error":{"code":"InvalidParameter"}}`),
		"401":                    fixedHandler(401, `{"error":{"code":"Unauthorized"}}`),
		"500":                    fixedHandler(500, `oops`),
		"200 empty decisions":    fixedHandler(200, `{"decisions":[]}`),
		"200 not json":           fixedHandler(200, `not json`),
		"200 two decisions":      fixedHandler(200, `{"decisions":[{"action":"GET","assetId":"/public","decision":"Allow"},{"action":"GET","assetId":"/public","decision":"Allow"}]}`),
		"200 other asset":        fixedHandler(200, `{"decisions":[{"action":"GET","assetId":"/other","decision":"Allow"}]}`),
		"200 other action":       fixedHandler(200, `{"decisions":[{"action":"POST","assetId":"/public","decision":"Allow"}]}`),
		"200 unknown decision":   fixedHandler(200, `{"decisions":[{"action":"GET","assetId":"/public","decision":"allow"}]}`),
		"200 decision is absent": fixedHandler(200, `{"decisions":[{"action":"GET","assetId":"/public"}]}`),
		"500 with allow body":    fixedHandler(500, `{"decisions":[{"action":"GET","assetId":"/public","decision":"Allow"}]}`),
		"200 allow body over the size limit": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"decisions":[{"action":"GET","assetId":"/public","decision":"Allow"}],"pad":"`)
			io.WriteString(w, strings.Repeat("a", 2<<20))
			io.WriteString(w, `"}`)
		},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			useSGNL(t, h)
			mustDeny(t, checkReq("alice", "/public"))
		})
	}
}

func TestSGNLUnreachableIsDenied(t *testing.T) {
	useSGNL(t, policyHandler(&recorder{}))
	sgnl_url = "http://127.0.0.1:1/unreachable"
	mustDeny(t, checkReq("alice", "/public"))
}

func TestBadSGNLURLIsDenied(t *testing.T) {
	useSGNL(t, policyHandler(&recorder{}))
	sgnl_url = ":bad"
	mustDeny(t, checkReq("alice", "/public"))
	sgnl_url = "{{SGNL Access API Endpoint}}"
	mustDeny(t, checkReq("alice", "/public"))
}

func TestSlowSGNLTimesOut(t *testing.T) {
	release := make(chan struct{})
	useSGNL(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}))
	t.Cleanup(func() { close(release) })
	sgnl_timeout = 200 * time.Millisecond
	start := time.Now()
	mustDeny(t, checkReq("alice", "/public"))
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Check took %v, want about the 200ms timeout", d)
	}
}

func TestListenAddr(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1": "127.0.0.1:8223",
		"::1":       "[::1]:8223",
		"[::1]":     "[::1]:8223",
		"localhost": "localhost:8223",
	}
	for host, want := range cases {
		if got := listenAddr(host, "8223"); got != want {
			t.Errorf("listenAddr(%q) = %q, want %q", host, got, want)
		}
	}
}

func TestRecoverInterceptorTurnsPanicIntoError(t *testing.T) {
	handler := func(ctx context.Context, req interface{}) (interface{}, error) { panic("boom") }
	resp, err := recoverInterceptor(context.Background(), nil, &grpc.UnaryServerInfo{}, handler)
	if resp != nil || status.Code(err) != codes.Internal {
		t.Errorf("got resp=%v err=%v, want nil and codes.Internal", resp, err)
	}
}
