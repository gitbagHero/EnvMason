package frontendinstall

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
)

type bootstrapTransport func(*http.Request) (*http.Response, error)

func (f bootstrapTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBootstrapHTTPPolicy(t *testing.T) {
	client := bootstrapClient()
	defer client.CloseIdleConnections()
	transport := client.Transport.(*http.Transport)
	if client.Timeout != 30*time.Second || transport.Proxy != nil || transport.DialContext == nil ||
		transport.TLSHandshakeTimeout != 10*time.Second || !transport.DisableCompression ||
		transport.TLSClientConfig != nil || client.Jar != nil {
		t.Fatal("unsafe bootstrap client")
	}
	file := BootstrapFile{Name: "nvm.sh", URI: nvmSource + "nvm.sh", Bytes: 3, Digest: digest([]byte("abc"))}
	for _, tc := range []struct {
		name           string
		status         int
		length         int64
		body, encoding string
		pass           bool
	}{
		{"ok", 200, 3, "abc", "", true}, {"chunked", 200, -1, "abc", "", true}, {"wrong digest", 200, 3, "abd", "", false},
		{"truncated", 200, -1, "ab", "", false}, {"oversize", 200, -1, "abcd", "", false}, {"mismatch", 200, 7, "abc", "", false},
		{"redirect", 302, 3, "abc", "", false}, {"unauthorized", 401, 3, "abc", "", false}, {"encoded", 200, 3, "abc", "gzip", false},
		{"partial", 206, 3, "abc", "", false}, {"unreachable", 0, 0, "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client.Transport = bootstrapTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.String() != file.URI || req.Method != "GET" || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
					t.Fatal("unexpected request")
				}
				if tc.status == 0 {
					return nil, errors.New("private")
				}
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Location": {"https://private.example"}, "Content-Encoding": {tc.encoding}}, ContentLength: tc.length, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			err := checkDownload(context.Background(), client, file)
			if calls != 1 || (err == nil) != tc.pass || (err != nil && strings.Contains(err.Error(), "private")) {
				t.Fatalf("unsafe download result: %v", err)
			}
		})
	}
}

func TestBootstrapPreflightRejectsBeforeIO(t *testing.T) {
	input := bootstrapInput()
	value := mustBootstrapPlan(t, input)
	run := func(ctx context.Context) (BootstrapPreflight, error) {
		return preflightBootstrap(ctx, input, value, BootstrapLocation{}, func() time.Time { return value.CreatedAt },
			func(context.Context, BootstrapFile) error { t.Fatal("unexpected network"); return nil })
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored")
	}
	value.Review.CreateFiles[0].URI = "https://private.example"
	if _, err := run(context.Background()); err == nil || !strings.Contains(err.Error(), "review") {
		t.Fatal("unreviewed URL accepted")
	}
	input.NVM = nodejs.NVM{State: nodejs.StateInstalled, Directory: "private"}
	value = mustBootstrapPlan(t, input)
	result, err := run(context.Background())
	if err != nil || result != (BootstrapPreflight{PlanID: value.ID}) {
		t.Fatalf("existing NVM: %+v, %v", result, err)
	}
}
