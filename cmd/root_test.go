package cmd_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tcurvelo/akhq-cli/cmd"
)

// newFakeAKHQ serves hand-written fixtures; an unknown URI gets a 404.
func newFakeAKHQ(t *testing.T, routes map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			http.SetCookie(w, &http.Cookie{Name: "JWT", Value: "test-token"})
			return
		}
		body, ok := routes[r.RequestURI]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if c, err := r.Cookie("JWT"); err != nil || c.Value != "test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func run(t *testing.T, akhq *httptest.Server, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	env := map[string]string{
		"AKHQ_URL":     akhq.URL,
		"AKHQ_CLUSTER": "local",
		"AKHQ_USER":    "alice",
		"AKHQ_PASS":    "secret",
	}
	var out, errOut bytes.Buffer
	err = cmd.NewRootCmd(args, func(k string) string { return env[k] }, &out, &errOut).Execute()
	return out.String(), errOut.String(), err
}

const groupsFixture = `[
  {"id": "billing", "offsets": [
    {"partition": 0, "offsetLag": 3},
    {"partition": 1, "offsetLag": 4}
  ]},
  {"id": "audit", "offsets": [
    {"partition": 0, "offsetLag": 10},
    {"partition": 1, "offsetLag": null}
  ]}
]`

func TestGroupsPrintsOffsetLagPerGroup(t *testing.T) {
	akhq := newFakeAKHQ(t, map[string]string{
		"/api/local/topic/orders/groups": groupsFixture,
	})

	stdout, _, err := run(t, akhq, "groups", "orders")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := "7\n10\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
}

func TestGroupsEscapesTopicName(t *testing.T) {
	akhq := newFakeAKHQ(t, map[string]string{
		"/api/local/topic/orders%2Fdlq%20%231/groups": groupsFixture,
	})

	stdout, _, err := run(t, akhq, "groups", "orders/dlq #1")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := "7\n10\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
}

func TestFailureWritesNothingToStdout(t *testing.T) {
	akhq := newFakeAKHQ(t, nil)

	stdout, _, err := run(t, akhq, "groups")

	if err == nil {
		t.Fatal("expected an error for missing topic argument")
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
}

func TestGroupsMissingOffsetsIsAnError(t *testing.T) {
	akhq := newFakeAKHQ(t, map[string]string{
		"/api/local/topic/orders/groups": `[{"id": "billing", "offsets": null}]`,
	})

	stdout, _, _ := run(t, akhq, "groups", "orders")

	if !strings.Contains(stdout, `group "billing" has no offsets`) {
		t.Errorf("stdout = %q, want a no-offsets error", stdout)
	}
}

func TestGroupsAcceptsFractionalLag(t *testing.T) {
	akhq := newFakeAKHQ(t, map[string]string{
		"/api/local/topic/orders/groups": `[{"id": "g", "offsets": [{"offsetLag": 3.0}, {"offsetLag": 1e1}]}]`,
	})

	stdout, _, _ := run(t, akhq, "groups", "orders")

	if want := "13\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
}

func TestTokenPrintsJWT(t *testing.T) {
	akhq := newFakeAKHQ(t, nil)

	stdout, _, err := run(t, akhq, "token")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := "AKHQ_TOKEN=test-token\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
}

func TestTokenFailsWhenLoginReturnsNoJWT(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/login", http.StatusSeeOther) // like AKHQ rejecting the form login
	}))
	t.Cleanup(srv.Close)
	env := map[string]string{"AKHQ_URL": srv.URL, "AKHQ_CLUSTER": "local", "AKHQ_USER": "alice", "AKHQ_PASS": "bad"}
	var out, errOut bytes.Buffer

	err := cmd.NewRootCmd([]string{"token"}, func(k string) string { return env[k] }, &out, &errOut).Execute()

	if err == nil || !strings.Contains(err.Error(), "no JWT") {
		t.Fatalf("err = %v, want a no-JWT error", err)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want empty", out.String())
	}
}

const countQuery = "/api/local/topic/t/data?partition=%d&searchByValue=%%22status%%22%%3A%%22delinquent%%22&timestamp=2026-12-04T10%%3A00%%3A00.000Z"

func countRoutes() map[string]string {
	rec := func(v string) string {
		return `{"partition":0,"offset":1,"value":"` + strings.ReplaceAll(v, `"`, `\"`) + `"}`
	}
	return map[string]string{
		"/api/local/topic/t/partitions": `[{"id":0},{"id":1}]`,
		fmt.Sprintf(countQuery, 0): `{"results":[` +
			rec(`{"status":"delinquent"}`) + `,` + // absent
			rec(`{"status":"delinquent","dunning_date":"2026-01-01"}`) + `,` + // set
			rec(`{"status":"delinquent","dunning_date":""}`) + // empty
			`],"after":"/api/local/topic/t/data?partition=0&page=2"}`,
		"/api/local/topic/t/data?partition=0&page=2": `{"results":[` +
			rec(`{"status":"delinquent","dunning_date":null}`) + `,` + // null
			rec(`{"status":"active"}`) + // server substring match can be wider than the field
			`],"after":""}`,
		fmt.Sprintf(countQuery, 1): `{"results":[],"after":""}`,
	}
}

func TestCountMatchesWhereAndMissing(t *testing.T) {
	srv := newFakeAKHQ(t, countRoutes())
	stdout, _, err := run(t, srv, "count", "t", "--since", "2026-12-04T10:00:00Z", "--where", "status=delinquent", "--missing", "dunning_date")
	if err != nil || stdout != "3\n" {
		t.Fatalf("got %q, %v; want 3 (absent, empty and null dunning_date)", stdout, err)
	}
}

func TestCountSurfacesServerError(t *testing.T) {
	srv := newFakeAKHQ(t, map[string]string{})
	_, _, err := run(t, srv, "count", "t", "--since", "1h")
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("want a 404 error, got %v", err)
	}
}

func TestCountRejectsBadSince(t *testing.T) {
	srv := newFakeAKHQ(t, countRoutes())
	if _, _, err := run(t, srv, "count", "t", "--since", "yesterday"); err == nil {
		t.Fatal("want an error for --since yesterday")
	}
}

// partitionServer answers /partitions with n partitions and delegates /data to onData.
func partitionServer(t *testing.T, n int, onData func(w http.ResponseWriter, r *http.Request, partition string)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login":
			http.SetCookie(w, &http.Cookie{Name: "JWT", Value: "test-token"})
		case strings.HasSuffix(r.URL.Path, "/partitions"):
			ids := make([]string, n)
			for i := range ids {
				ids[i] = fmt.Sprintf(`{"id":%d}`, i)
			}
			_, _ = w.Write([]byte("[" + strings.Join(ids, ",") + "]"))
		default:
			onData(w, r, r.URL.Query().Get("partition"))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCountConcurrencyBoundsParallelRequests(t *testing.T) {
	for _, tc := range []struct {
		flag    string
		wantMax int32
	}{{"1", 1}, {"4", 4}} {
		var inflight, peak atomic.Int32
		srv := partitionServer(t, 8, func(w http.ResponseWriter, r *http.Request, _ string) {
			n := inflight.Add(1)
			defer inflight.Add(-1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			time.Sleep(50 * time.Millisecond)
			_, _ = w.Write([]byte(`{"results":[],"after":""}`))
		})
		stdout, _, err := run(t, srv, "count", "t", "--since", "1h", "--concurrency", tc.flag)
		if err != nil || stdout != "0\n" {
			t.Fatalf("--concurrency %s: got %q, %v", tc.flag, stdout, err)
		}
		if peak.Load() != tc.wantMax {
			t.Errorf("--concurrency %s: peak %d parallel requests, want %d", tc.flag, peak.Load(), tc.wantMax)
		}
	}
}

func TestCountFailureCancelsOtherPartitions(t *testing.T) {
	srv := partitionServer(t, 4, func(w http.ResponseWriter, r *http.Request, partition string) {
		if partition == "0" {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		select { // hang until the client gives up
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	})
	start := time.Now()
	_, _, err := run(t, srv, "count", "t", "--since", "1h", "--concurrency", "4")
	if err == nil || !strings.Contains(err.Error(), "partition 0") {
		t.Fatalf("want a partition 0 error, got %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %v; the hanging partitions were not cancelled", d)
	}
}

func TestCountRejectsZeroConcurrency(t *testing.T) {
	srv := newFakeAKHQ(t, countRoutes())
	if _, _, err := run(t, srv, "count", "t", "--concurrency", "0"); err == nil {
		t.Fatal("want an error for --concurrency 0")
	}
}
