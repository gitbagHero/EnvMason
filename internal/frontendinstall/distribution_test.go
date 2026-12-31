package frontendinstall

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	testDistribution = "Node LTS archive fixture"
	testFilename     = "node-v26.15.1-darwin-arm64.tar.xz"
)

func nodeFileResponse(req *http.Request) *http.Response {
	data := testDistribution
	if strings.HasSuffix(req.URL.Path, "/SHASUMS256.txt") {
		data = strings.TrimPrefix(digest([]byte(testDistribution)), "sha256:") + "  " + testFilename + "\n"
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(data)), ContentLength: int64(len(data))}
}

func TestDistributionBindsAction(t *testing.T) {
	i := runtimeInput()
	original, err := BuildRuntimePlan(i, mustRuntime(t, i), i.ObservedAt)
	if err != nil {
		t.Fatal(err)
	}
	var urls []string
	client := &http.Client{Transport: bootstrapTransport(func(req *http.Request) (*http.Response, error) {
		urls = append(urls, req.URL.String())
		return nodeFileResponse(req), nil
	})}
	now := func() time.Time { return i.ObservedAt }
	bound, err := withDistribution(context.Background(), client, original, now)
	const root = "https://nodejs.org/dist/v26.15.1/"
	if err != nil || !reflect.DeepEqual(urls, []string{root + "SHASUMS256.txt", root + testFilename}) {
		t.Fatalf("distribution fetch: %v", err)
	}
	if bound.ID == original.ID || original.Actions[0].Download.Bytes != nil || *bound.Actions[0].Download.Bytes != int64(len(testDistribution)) ||
		bound.Actions[0].Risk != original.Actions[0].Risk || bound.DefaultImpact != DefaultCreated {
		t.Fatal("invalid binding or mutated original")
	}
	checks := bound.Actions[0].Preconditions
	if checks[len(checks)-1].Expected != digest([]byte(testDistribution)) {
		t.Fatal("missing archive hash")
	}
	if _, err := withDistribution(context.Background(), client, bound, now); err == nil {
		t.Fatal("accepted second binding")
	}
	i = runtimeInput("26.15.1")
	present, err := BuildRuntimePlan(i, mustRuntime(t, i), i.ObservedAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := withDistribution(context.Background(), client, present, now); err != nil || len(urls) != 2 {
		t.Fatal("satisfied target triggered a request")
	}
}

func TestDistributionRejectsInvalidEvidence(t *testing.T) {
	hash := strings.Repeat("a", 64)
	line := hash + "  " + testFilename
	for _, data := range []string{"", line + "\n" + line, line + ".sig", strings.ToUpper(hash) + "  " + testFilename, "bad  " + testFilename, line + " extra"} {
		if _, err := distributionDigest([]byte(data), testFilename); err == nil {
			t.Fatal("unsafe manifest")
		}
	}
	i := runtimeInput()
	before, err := BuildRuntimePlan(i, mustRuntime(t, i), i.ObservedAt)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"redirect", "size", "expired", "checksum", "encoded", "truncated"} {
		t.Run(mode, func(t *testing.T) {
			at := i.ObservedAt
			client := &http.Client{Transport: bootstrapTransport(func(req *http.Request) (*http.Response, error) {
				r := nodeFileResponse(req)
				switch mode {
				case "redirect":
					r.StatusCode = 302
				case "size":
					r.ContentLength = maxChecksums + 1
				case "expired":
					at = before.ExpiresAt
				case "checksum":
					if strings.HasSuffix(req.URL.Path, ".xz") {
						r.Body = io.NopCloser(strings.NewReader(strings.Repeat("x", len(testDistribution))))
					}
				case "encoded":
					r.Header = http.Header{"Content-Encoding": {"gzip"}}
				case "truncated":
					r.ContentLength++
				}
				return r, nil
			})}
			got, err := withDistribution(context.Background(), client, before, func() time.Time { return at })
			if err == nil || !reflect.DeepEqual(got, RuntimePlan{}) {
				t.Fatal("invalid artifact accepted")
			}
		})
	}
}
