package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestUIServingPathHandling guards the os.Root-based UI file access:
// request paths must not escape uiDistDir, even through symlinks, while
// valid ".."-prefixed asset names still work.
func TestUIServingPathHandling(t *testing.T) {
	dist := t.TempDir()
	write(t, filepath.Join(dist, "index.html"), "UI OK")
	write(t, filepath.Join(dist, "app.js"), "ASSET OK")
	write(t, filepath.Join(dist, "..config"), "DOTDOT CONFIG OK")

	outside := t.TempDir()
	secretPath := filepath.Join(outside, "secret.txt")
	secret := "TOP-SECRET-OUTSIDE-UI-DIST"
	write(t, secretPath, secret)
	if err := os.Symlink(secretPath, filepath.Join(dist, "leak")); err != nil {
		t.Fatal(err)
	}

	s := NewServerWithOptions(
		stubService{},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		map[string]struct{}{"management_key_dev_123456": {}},
		Options{RequestTimeout: 15 * time.Second, UIEnabled: true, UIDistDir: dist},
	)
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	client := &http.Client{
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}

	tests := []struct {
		path   string
		status int
		body   string
	}{
		{"/ui/", http.StatusOK, "UI OK"},
		{"/ui/app.js", http.StatusOK, "ASSET OK"},
		{"/ui/..config", http.StatusOK, "DOTDOT CONFIG OK"},
		{"/ui/%2e%2e/%2e%2e/etc/passwd", http.StatusBadRequest, "invalid URL path"},
		{"/ui/leak", http.StatusInternalServerError, "ui asset lookup failed"},
	}

	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			resp, err := client.Get(ts.URL + tc.path)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tc.status || !strings.Contains(string(body), tc.body) {
				t.Fatalf("got status=%d body=%q, want status=%d body containing %q", resp.StatusCode, body, tc.status, tc.body)
			}
			if strings.Contains(string(body), secret) {
				t.Fatalf("leaked outside file via %s", tc.path)
			}
		})
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
