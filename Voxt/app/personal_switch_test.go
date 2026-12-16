package main

// scripts/personal-switch.sh on made-up apps and data in a temporary folder:
// whatever happens, the app and the data in use before are still there.

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// switchMac is a fake Mac with one app installed and a data folder.
type switchMac struct {
	t                                  *testing.T
	installed, library, backups, built string
}

func newSwitchMac(t *testing.T) switchMac {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS's codesign, lsof and cp -c")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := switchMac{t, filepath.Join(root, "Applications/Voxt.app"), filepath.Join(root, "Support/VoxtNew"),
		filepath.Join(root, "Voxt Backups"), filepath.Join(root, "build/Voxt.app")}
	m.app(m.installed, "2.2.0")
	m.app(m.built, "2.2.0-personal.1")
	m.write(filepath.Join(m.library, "voxtnew.db"), "day one")
	m.write(filepath.Join(m.library, "audio/take.wav"), "sound")
	// A socket a crash left; its first path is short, as macOS wants.
	short := filepath.Join("/tmp", fmt.Sprintf("voxt-switch-%d.sock", os.Getpid()))
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: short, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close()
	if err := os.Rename(short, filepath.Join(m.library, "history.sock")); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m switchMac) write(path, text string) {
	m.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		m.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		m.t.Fatal(err)
	}
}

func (m switchMac) app(path, version string) {
	m.t.Helper()
	m.write(filepath.Join(path, "Contents/MacOS/Voxt"), "#!/bin/sh\nsleep 60\n")
	m.write(filepath.Join(path, "Contents/Info.plist"), fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>CFBundleExecutable</key><string>Voxt</string>
<key>CFBundleIdentifier</key><string>test.voxt.switch</string>
<key>CFBundleShortVersionString</key><string>%s</string>
</dict></plist>`, version))
	if out, err := exec.Command("codesign", "--force", "--sign", "-", path).CombinedOutput(); err != nil {
		m.t.Fatalf("codesign: %v\n%s", err, out)
	}
}

func (m switchMac) run(env []string, args ...string) (string, error) {
	cmd := exec.Command("bash", append([]string{"scripts/personal-switch.sh",
		"--installed", m.installed, "--library", m.library, "--backups", m.backups}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (m switchMac) mustRun(args ...string) {
	m.t.Helper()
	if out, err := m.run(nil, args...); err != nil {
		m.t.Fatalf("%v: %v\n%s", args, err, out)
	}
}

// want checks the version of an app and the text of a database.
func (m switchMac) want(app, version, library, text string) {
	m.t.Helper()
	plist, err := os.ReadFile(filepath.Join(app, "Contents/Info.plist"))
	if err != nil || !strings.Contains(string(plist), "<string>"+version+"</string>") {
		m.t.Errorf("%s is not Voxt %s (%v)", app, version, err)
	}
	if db, err := os.ReadFile(filepath.Join(library, "voxtnew.db")); string(db) != text {
		m.t.Errorf("the database of %s is %q (%v), want %q", library, db, err, text)
	}
	if _, err := os.Stat(filepath.Join(library, "audio/take.wav")); err != nil {
		m.t.Error(err)
	}
}

// saved lists the backups made, oldest first.
func (m switchMac) saved() []string {
	m.t.Helper()
	dirs, err := filepath.Glob(filepath.Join(m.backups, "*"))
	if err != nil {
		m.t.Fatal(err)
	}
	return dirs
}

func (m switchMac) clean() {
	m.t.Helper()
	for _, dir := range []string{m.installed, m.library} {
		if left, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), ".voxt-switch.*")); len(left) > 0 {
			m.t.Errorf("left behind: %v", left)
		}
	}
}

func TestPersonalSwitchAndBack(t *testing.T) {
	m := newSwitchMac(t)
	m.mustRun("install", m.built)
	m.want(m.installed, "2.2.0-personal.1", m.library, "day one")
	first := m.saved()[0]
	m.want(filepath.Join(first, "Voxt.app"), "2.2.0", filepath.Join(first, "VoxtNew"), "day one")

	// Going back to the old app keeps what was dictated since.
	m.write(filepath.Join(m.library, "voxtnew.db"), "day two")
	m.mustRun("restore", first)
	m.want(m.installed, "2.2.0", m.library, "day two")
	m.want(filepath.Join(first, "Voxt.app"), "2.2.0", filepath.Join(first, "VoxtNew"), "day one")

	// With --data the old data comes back and today's is kept.
	known := m.saved()
	m.mustRun("restore", first, "--data")
	m.want(m.installed, "2.2.0", m.library, "day one")
	for _, dir := range m.saved() {
		if !strings.Contains(strings.Join(known, "\n"), dir) {
			m.want(filepath.Join(dir, "Voxt.app"), "2.2.0", filepath.Join(dir, "VoxtNew"), "day two")
		}
	}
	if n := len(m.saved()); n != 3 {
		t.Errorf("%d backups, want 3", n)
	}
	m.clean()
}

func TestPersonalSwitchStopsWhileVoxtRuns(t *testing.T) {
	m := newSwitchMac(t)
	refused := func(what string) {
		t.Helper()
		out, err := m.run(nil, "install", m.built)
		if err == nil || !strings.Contains(out, "Voxt is running") {
			t.Errorf("%s: %v\n%s", what, err, out)
		}
		m.want(m.installed, "2.2.0", m.library, "day one")
		if len(m.saved()) != 0 {
			t.Errorf("%s: made a backup", what)
		}
	}
	// The data in use by a Voxt started from elsewhere: here, this test.
	db, err := os.Open(filepath.Join(m.library, "voxtnew.db"))
	if err != nil {
		t.Fatal(err)
	}
	refused("an open database")
	db.Close()

	voxt := exec.Command(filepath.Join(m.installed, "Contents/MacOS/Voxt"))
	if err := voxt.Start(); err != nil {
		t.Fatal(err)
	}
	refused("a running app")
	if err := voxt.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = voxt.Wait() // killed: always an error
	m.mustRun("install", m.built)
}

// The last step fails, after the old app and the old data were moved away.
func TestPersonalSwitchPutsEverythingBackOnFailure(t *testing.T) {
	m := newSwitchMac(t)
	m.mustRun("install", m.built)
	m.write(filepath.Join(m.library, "voxtnew.db"), "day two")
	bin := t.TempDir()
	m.write(filepath.Join(bin, "mv"), `#!/bin/sh
if [ "$2" = "$FAIL_TO" ] && [ ! -e "$0.failed" ]; then touch "$0.failed"; exit 1; fi
exec /bin/mv "$@"
`)
	out, err := m.run([]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "FAIL_TO=" + m.installed}, "restore", m.saved()[0], "--data")
	if _, statErr := os.Stat(filepath.Join(bin, "mv.failed")); err == nil || statErr != nil {
		t.Fatalf("the last step did not fail: %v, %v\n%s", err, statErr, out)
	}
	m.want(m.installed, "2.2.0-personal.1", m.library, "day two")
	m.clean()
}
