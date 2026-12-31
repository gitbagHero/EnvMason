//go:build unix

package frontendinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func testHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestBootstrapDestination(t *testing.T) {
	home := testHome(t)
	for _, loc := range []BootstrapLocation{{Home: "/"}, {Home: "private"}, {Home: home + "/."}, {Home: home, NVMDir: "private"}, {Home: home, XDGConfigHome: "private"}} {
		if _, err := inspectDestination(loc); err == nil || strings.Contains(err.Error(), "private") {
			t.Fatal("unsafe destination")
		}
	}
	if err := os.Chmod(home, 0777); err != nil {
		t.Fatal(err)
	}
	if _, err := inspectDestination(BootstrapLocation{Home: home}); err == nil {
		t.Fatal("writable home")
	}
	home = testHome(t)
	link := filepath.Join(testHome(t), "link")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	if _, err := inspectDestination(BootstrapLocation{Home: link}); err == nil {
		t.Fatal("symlink home")
	}
	if err := os.Symlink("missing", filepath.Join(home, ".nvm")); err != nil {
		t.Fatal(err)
	}
	if _, err := inspectDestination(BootstrapLocation{Home: home}); err == nil {
		t.Fatal("dangling destination")
	}
}

func TestBootstrapPreflightRechecks(t *testing.T) {
	input := bootstrapInput()
	value := mustBootstrapPlan(t, input)
	for _, test := range []struct {
		name      string
		wantCalls int
	}{
		{"ok", 3}, {"already present", 0}, {"failed download", 1}, {"expired", 1}, {"cancelled", 1}, {"final expiry", 3}, {"new directory", 3}, {"replaced home", 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := testHome(t)
			dest := filepath.Join(home, ".nvm")
			if test.name == "already present" {
				if err := os.Mkdir(dest, 0700); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			now := value.CreatedAt
			calls := 0
			got, err := preflightBootstrap(ctx, input, value, BootstrapLocation{Home: home}, func() time.Time { return now }, func(_ context.Context, file BootstrapFile) error {
				if !reflect.DeepEqual(file, value.Review.CreateFiles[calls]) {
					t.Fatal("pin mismatch")
				}
				calls++
				switch test.name {
				case "failed download":
					return errors.New("failed")
				case "expired":
					now = value.ExpiresAt
				case "cancelled":
					cancel()
				case "final expiry":
					if calls == 3 {
						now = value.ExpiresAt
					}
				case "new directory":
					if calls == 3 {
						if err := os.Mkdir(dest, 0700); err != nil {
							t.Fatal(err)
						}
					}
				case "replaced home":
					if calls == 3 {
						if err := os.Rename(home, home+".old"); err != nil {
							t.Fatal(err)
						}
						if err := os.Mkdir(home, 0700); err != nil {
							t.Fatal(err)
						}
					}
				}
				return nil
			})
			if calls != test.wantCalls {
				t.Fatalf("calls = %d, err = %v", calls, err)
			}
			if test.name == "ok" {
				if err != nil || got != (BootstrapPreflight{PlanID: value.ID, VerifiedFiles: 3, VerifiedBytes: 154222}) {
					t.Fatalf("result=%+v err=%v", got, err)
				}
				if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
					t.Fatal("unexpected write")
				}
			} else if err == nil || got != (BootstrapPreflight{}) || strings.Contains(err.Error(), home) {
				t.Fatal("partial result or sensitive error")
			}
		})
	}
}
