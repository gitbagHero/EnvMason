package frontendinstall

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"debug/macho"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

type testMember struct {
	name, body string
	kind       byte
}

func fixtureArchive(t *testing.T, members ...testMember) []byte {
	t.Helper()
	var out bytes.Buffer
	compressed := gzip.NewWriter(&out)
	writer := tar.NewWriter(compressed)
	for _, member := range members {
		h := tar.Header{Name: member.name, Typeflag: member.kind, Size: int64(len(member.body)), Mode: 0755}
		if member.kind == tar.TypeSymlink {
			h.Linkname = "../private"
		}
		if err := writer.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(member.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func archiveSRI(data []byte) string {
	sum := sha512.Sum512(data)
	return "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
}

var coreManifest = testMember{"package/package.json", `{"name":"corepack","engines":{"node":"^22.22.2 || ^24.15.0 || >=26.0.0"},"version":"0.37.0","bin":{"corepack":"./dist/corepack.js","pnpm":"./dist/pnpm.js"}}`, tar.TypeReg}
var coreEntry = testMember{"package/dist/corepack.js", "test command", tar.TypeReg}

func TestVerifyToolArchives(t *testing.T) {
	valid := fixtureArchive(t, coreManifest, coreEntry)
	r := versiondata.ToolRelease{Name: "corepack", NodeEngine: "^22.22.2 || ^24.15.0 || >=26.0.0", Version: "0.37.0", Integrity: archiveSRI(valid)}
	entry, err := verifyArchive(context.Background(), r, valid)
	if err != nil || entry.Entry != "dist/corepack.js" || entry.EntryDigest != digest([]byte(coreEntry.body)) {
		t.Fatal("wrong selected command")
	}
	if _, err := verifyArchive(context.Background(), r, valid[:len(valid)-1]); err == nil || !strings.Contains(err.Error(), "SHA-512") {
		t.Fatal("unchecked integrity")
	}
	for name, body := range map[string][]byte{
		"bad gzip":           []byte("private"),
		"trailer":            append(bytes.Clone(valid), 'x'),
		"truncated":          valid[:len(valid)-2],
		"concatenated":       append(bytes.Clone(valid), valid...),
		"missing":            fixtureArchive(t, coreManifest),
		"changed engine":     fixtureArchive(t, testMember{"package/package.json", strings.Replace(coreManifest.body, "26.0.0", "26.1.0", 1), tar.TypeReg}, coreEntry),
		"identity":           fixtureArchive(t, testMember{"package/package.json", strings.ReplaceAll(coreManifest.body, "corepack", "private"), tar.TypeReg}, coreEntry),
		"unsafe bin":         fixtureArchive(t, testMember{"package/package.json", strings.ReplaceAll(coreManifest.body, "./dist/corepack.js", "../private"), tar.TypeReg}, coreEntry),
		"duplicate":          fixtureArchive(t, coreManifest, coreEntry, coreEntry),
		"case alias":         fixtureArchive(t, coreManifest, coreEntry, testMember{"package/DIST/corepack.js", "private", tar.TypeReg}),
		"traversal":          fixtureArchive(t, coreManifest, coreEntry, testMember{"package/../private", "bad", tar.TypeReg}),
		"symlink":            fixtureArchive(t, coreManifest, coreEntry, testMember{"package/link", "", tar.TypeSymlink}),
		"oversized manifest": fixtureArchive(t, testMember{"package/package.json", strings.Repeat(" ", maxManifest+1), tar.TypeReg}, coreEntry),
	} {
		t.Run(name, func(t *testing.T) {
			copy := r
			copy.Integrity = archiveSRI(body)
			got, err := verifyArchive(context.Background(), copy, body)
			if err == nil || strings.Contains(err.Error(), "private") || got != (VerifiedArchive{}) {
				t.Fatal("unsafe archive accepted")
			}
		})
	}
}

func TestNativeToolArchiveArchitecture(t *testing.T) {
	manifest := testMember{"package/package.json", `{"name":"@pnpm/exe.darwin-arm64","version":"12.31.0","os":["darwin"],"cpu":["arm64"]}`, tar.TypeReg}
	for _, cpu := range []macho.Cpu{macho.CpuAmd64, macho.CpuArm64} {
		header := make([]byte, 32)
		binary.LittleEndian.PutUint32(header, macho.Magic64)
		binary.LittleEndian.PutUint32(header[4:], uint32(cpu))
		binary.LittleEndian.PutUint32(header[12:], uint32(macho.TypeExec))
		body := fixtureArchive(t, manifest, testMember{"package/pnpm", string(header), tar.TypeReg})
		r := versiondata.ToolRelease{Name: "@pnpm/exe.darwin-arm64", Version: "12.31.0", Integrity: archiveSRI(body)}
		_, err := verifyArchive(context.Background(), r, body)
		if (err == nil) != (cpu == macho.CpuArm64) {
			t.Fatalf("wrong platform check: %v", err)
		}
	}
}

func TestToolArchivesBoundToReview(t *testing.T) {
	i, tools := selectedTools(true, true)
	data := fixtureArchive(t, coreManifest, coreEntry)
	tools.Corepack.Body = bytes.ReplaceAll(tools.Corepack.Body, []byte(base64.StdEncoding.EncodeToString(make([]byte, 64))), []byte(strings.TrimPrefix(archiveSRI(data), "sha512-")))
	runtime := mustRuntime(t, i)
	review, err := ReviewTools(i, runtime, tools, i.ObservedAt)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	client := &http.Client{Transport: bootstrapTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != "GET" || req.URL.String() != review.Releases[calls].Tarball {
			t.Fatal("unexpected request")
		}
		calls++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(data))}, nil
	})}
	check := func() {
		got, err := checkToolArchives(context.Background(), i, runtime, tools, review, client, func() time.Time { return i.ObservedAt })
		if err == nil || !reflect.DeepEqual(got, ArchiveReview{}) {
			t.Fatal("partial result or unsafe success")
		}
	}
	check()
	if calls != 2 {
		t.Fatalf("download continued after failure: %d", calls)
	}
	review.Releases[0].Tarball = "https://private.example"
	check()
	if calls != 2 {
		t.Fatal("contacted unreviewed source")
	}
	i, tools = selectedTools(false, false)
	runtime = mustRuntime(t, i)
	review, err = ReviewTools(i, runtime, tools, i.ObservedAt)
	if err != nil {
		t.Fatal(err)
	}
	got, err := checkToolArchives(context.Background(), i, runtime, tools, review, client, func() time.Time { return i.ObservedAt })
	if err != nil || calls != 2 || len(got.Archives) != 0 || got.ToolReviewID != review.ID {
		t.Fatal("expected zero downloads")
	}
}
