package cmd_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
