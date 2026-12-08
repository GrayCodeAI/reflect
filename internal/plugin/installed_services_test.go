package plugin

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/trust"
)

func TestInstalledServicesHonorTrustAndActivation(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	t.Setenv("REFLECT_Y0_FOLDER_TRUST", "1")
	project := t.TempDir()
	marker := filepath.Join(t.TempDir(), "was-executed")
	t.Setenv("REFLECT_SERVICE_TEST_MARKER", marker)
	managed := t.TempDir()
	name := "example.maintainer"
	manifest := ManifestV2{Name: name, Version: "1.0.0", Services: []ManifestService{
		{Name: "ledger", Command: "bin/worker", Args: []string{"two words"}, Requires: []string{"clock"}, StopArgs: []string{}},
		{Name: "worker", Command: "bin/worker"},
	}}
	write := func(root string) string {
		t.Helper()
		dir := filepath.Join(root, name)
		if err := WriteManifestV2(dir, &manifest); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "bin"), 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "bin", "worker")
		if err := os.WriteFile(path, []byte("#!/bin/sh\ntouch \"$REFLECT_SERVICE_TEST_MARKER\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		return resolved
	}
	local := write(filepath.Join(project, ".reflect", "plugins"))
	list := func(want string) {
		t.Helper()
		got, err := InstalledServices(project, name)
		if err != nil {
			t.Fatal(err)
		}
		if want == "" {
			if len(got) != 0 {
				t.Fatalf("unexpected services %+v", got)
			}
			return
		}
		if len(got) != 2 || got[0].Name != "package.example.maintainer.ledger" || got[0].Executable != want || !slices.Equal(got[0].Args, []string{"two words"}) || !slices.Equal(got[0].Requires, []string{"clock"}) || got[0].StopArgs == nil || len(got[0].StopArgs) != 0 || got[1].StopArgs != nil {
			t.Fatalf("wrong services: %#v", got)
		}
	}
	list("")
	if err := SetInstalledEnabled(project, name, true); err == nil {
		t.Fatal("untrusted project activated")
	}
	store, err := trust.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Trust(project, "test"); err != nil {
		t.Fatal(err)
	}
	list("")
	if err := SetInstalledEnabled(project, name, true); err != nil {
		t.Fatal(err)
	}
	list(local)
	admin := write(managed)
	t.Setenv("REFLECT_MANAGED_PLUGINS", managed)
	list("")
	if err := SetInstalledEnabled(project, name, true); err != nil {
		t.Fatal(err)
	}
	list(admin)
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	list(local)
	if err := store.Untrust(project); err != nil {
		t.Fatal(err)
	}
	list("")
	// Every discover/activate call was metadata-only.
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("unexpected executable side effects: %v", err)
	}
}

func TestInstalledServiceConfinementAndPackageSelection(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	project := t.TempDir()
	write := func(name, cmd string) string {
		t.Helper()
		dir := filepath.Join(pluginsDir(), name)
		m := ManifestV2{Name: name, Version: "1.0.0", Services: []ManifestService{{Name: "local", Command: cmd}}}
		if err := WriteManifestV2(dir, &m); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	ok := write("ready", "worker")
	if err := os.WriteFile(filepath.Join(ok, "worker"), []byte("example"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SetInstalledEnabled(project, "ready", true); err != nil {
		t.Fatal(err)
	}
	bad := write("broken", "link")
	if err := SetInstalledEnabled(project, "broken", true); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "worker")
	if err := os.WriteFile(outside, []byte("external"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(bad, "link")); err != nil {
		t.Fatal(err)
	}
	// Resolve on each discovery, including when the active manifest is edited
	// in place after installation or a trusted workspace is updated.
	for _, path := range []string{"link", outside, "../outside", "missing", "."} {
		write("broken", path)
		if _, err := InstalledServices(project, "broken"); err == nil {
			t.Errorf("accepted unsafe executable %q", path)
		}
		got, err := InstalledServices(project, "ready")
		if err != nil || len(got) != 1 || got[0].Name != "package.ready.local" {
			t.Fatalf("unrelated broken package affected discovery: %+v, %v", got, err)
		}
	}
	if runtime.GOOS != "windows" {
		write("broken", "file")
		if err := os.WriteFile(filepath.Join(bad, "file"), []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := InstalledServices(project, "broken"); err == nil {
			t.Fatal("accepted nonexecutable file")
		}
	}
	write("broken", "link")
	if err := os.Remove(filepath.Join(bad, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, "allowed"), []byte("example"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("allowed", filepath.Join(bad, "link")); err != nil {
		t.Fatal(err)
	}
	got, err := InstalledServices(project, "broken")
	if err != nil || len(got) != 1 || filepath.Base(got[0].Executable) != "allowed" {
		t.Fatalf("internal symlink: %+v, %v", got, err)
	}
	write("broken", "../invalid")
	if err := SetInstalledEnabled(project, "broken", false); err != nil {
		t.Fatal("unable to deactivate broken package:", err)
	}
	if got, err := InstalledServices(project); err != nil || len(got) != 1 {
		t.Fatalf("inactive broken package affected discovery: %+v, %v", got, err)
	}
}

func TestServiceOnlyPackageUsesExistingInstaller(t *testing.T) {
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	project, src := t.TempDir(), t.TempDir()
	m := ManifestV2{Name: "fixture", Version: "1.0.0", Services: []ManifestService{{Name: "worker", Command: "worker", StopArgs: []string{}}}}
	if !m.IsV2() || len(m.ValidateV2()) != 0 {
		t.Fatal("service-only manifest invalid")
	}
	if err := os.WriteFile(filepath.Join(src, "worker"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteManifestV2(src, &m); err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseManifestV2(src)
	if err != nil || !reflect.DeepEqual(parsed.Services, m.Services) {
		t.Fatalf("lost empty stop hook: %#v, %v", parsed, err)
	}
	if err := Install(src); err != nil {
		t.Fatal(err)
	}
	if err := SetInstalledEnabled(project, m.Name, true); err != nil {
		t.Fatal(err)
	}
	if got, err := InstalledServices(project, m.Name); err != nil || len(got) != 1 {
		t.Fatalf("installed service missing: %+v %v", got, err)
	}
	if err := Uninstall(m.Name); err != nil {
		t.Fatal(err)
	}
	if err := Install(src); err != nil {
		t.Fatal(err)
	}
	if got, err := InstalledServices(project, m.Name); err != nil || len(got) != 0 {
		t.Fatalf("reinstallation inherited activation: %+v %v", got, err)
	}
	for _, name := range []string{"", "x.worker", "Bad Name", "../../worker", "worker"} {
		m.Services = append(m.Services[:1], ManifestService{Name: name, Command: "worker"})
		if len(m.ValidateV2()) == 0 {
			t.Fatalf("accepted invalid/duplicate service %q", name)
		}
		if err := WriteManifestV2(src, &m); err != nil {
			t.Fatal(err)
		}
		if err := Install(src); err == nil {
			t.Fatalf("installer accepted service %q", name)
		}
	}
}
