package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

// The data directory must not depend on the process working directory: deleting
// or re-cloning the source tree used to wipe the observability history.
func TestDataDirUnderHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WECOM_DATA_DIR", "")

	got := dataDir()
	want := filepath.Join(home, ".nekodispatch")
	if got != want {
		t.Fatalf("dataDir = %q, want %q", got, want)
	}

	// A different working directory must resolve to the same place.
	other := t.TempDir()
	t.Chdir(other)
	if again := dataDir(); again != want {
		t.Fatalf("dataDir from %q = %q, want %q", other, again, want)
	}
}

// A relative override resolves against HOME so it stays stable across cwds.
func TestDataDirRelativeOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WECOM_DATA_DIR", "custom-state")

	want := filepath.Join(home, "custom-state")
	if got := dataDir(); got != want {
		t.Fatalf("dataDir = %q, want %q", got, want)
	}
}

// An absolute override is used verbatim.
func TestDataDirAbsoluteOverride(t *testing.T) {
	abs := t.TempDir()
	t.Setenv("WECOM_DATA_DIR", abs)

	if got := dataDir(); got != abs {
		t.Fatalf("dataDir = %q, want %q", got, abs)
	}
}

// -stats-dir keeps winning over the default location.
func TestStatsDirHonoursExplicitFlag(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	explicit := t.TempDir()
	if got := statsDir(config{statsDir: explicit}); got != explicit {
		t.Fatalf("statsDir = %q, want the explicit value %q", got, explicit)
	}
	if got := statsDir(config{}); got != filepath.Join(home, ".nekodispatch") {
		t.Fatalf("statsDir default = %q", got)
	}
}

// Ensure the resolved directory is actually creatable, which is what OpenStore
// relies on at startup.
func TestDataDirCreatable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WECOM_DATA_DIR", "")

	dir := dataDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("cannot create %q: %v", dir, err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("stat %q: %v", dir, err)
	}
}

func TestRenamePreservesLegacyDeploymentAndHonoursOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WECOM_DATA_DIR", "")
	legacy := filepath.Join(home, ".wecom-bot")
	if err := os.Mkdir(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	if got := dataDir(); got != legacy {
		t.Fatal("lost old deployment", got)
	}
	t.Setenv("WECOM_DATA_DIR", "legacy-path")
	t.Setenv("NEKODISPATCH_DATA_DIR", "current-path")
	if got := dataDir(); got != filepath.Join(home, "current-path") {
		t.Fatal(got)
	}
}
