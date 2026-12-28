package clip

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The tests run on a window station of their own, which has its own clipboard.
// They do not touch the clipboard of the user.
const isolated = "SEAMLESS_CLIPBOARD_TEST"

func TestMain(m *testing.M) {
	if os.Getenv(isolated) != "" {
		os.Exit(m.Run())
	}
	code, err := runIsolated()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	os.Exit(code)
}

// runIsolated runs this test program again on a new window station.
func runIsolated() (int, error) {
	const allAccess = 0x000F037F // WINSTA_ALL_ACCESS and the standard rights
	station, _, err := user32.NewProc("CreateWindowStationW").Call(0, 0, allAccess, 0)
	if station == 0 {
		return 0, fmt.Errorf("CreateWindowStation: %w", err)
	}
	buf := make([]uint16, 256)
	const uoiName = 2
	if r, _, err := user32.NewProc("GetUserObjectInformationW").Call(station, uoiName,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(2*len(buf)), 0); r == 0 {
		return 0, fmt.Errorf("GetUserObjectInformation: %w", err)
	}
	if r, _, err := user32.NewProc("SetProcessWindowStation").Call(station); r == 0 {
		return 0, fmt.Errorf("SetProcessWindowStation: %w", err)
	}
	name, _ := windows.UTF16PtrFromString("test")
	const genericAll = 0x10000000
	if d, _, err := user32.NewProc("CreateDesktopW").Call(uintptr(unsafe.Pointer(name)),
		0, 0, 0, genericAll, 0); d == 0 {
		return 0, fmt.Errorf("CreateDesktop: %w", err)
	}
	os.Setenv(isolated, "1")
	self, err := os.Executable()
	if err != nil {
		return 0, err
	}
	line, _ := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{self}, os.Args[1:]...)))
	desktop, _ := windows.UTF16PtrFromString(windows.UTF16ToString(buf) + `\test`)
	start := windows.StartupInfo{
		Desktop: desktop, Flags: windows.STARTF_USESTDHANDLES,
		StdOutput: windows.Handle(os.Stdout.Fd()), StdErr: windows.Handle(os.Stderr.Fd()),
	}
	start.Cb = uint32(unsafe.Sizeof(start))
	for _, h := range []windows.Handle{start.StdOutput, start.StdErr} {
		windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT)
	}
	var p windows.ProcessInformation
	if err := windows.CreateProcess(nil, line, nil, nil, true, 0, nil, nil, &start, &p); err != nil {
		return 0, fmt.Errorf("CreateProcess: %w", err)
	}
	if _, err := windows.WaitForSingleObject(p.Process, windows.INFINITE); err != nil {
		return 0, err
	}
	var code uint32
	err = windows.GetExitCodeProcess(p.Process, &code)
	return int(code), err
}

// powershell acts as another application.
func powershell(t *testing.T, script string) string {
	t.Helper()
	cmd := exec.Command("powershell.exe", "-NoProfile", "-STA", "-Command",
		"[Console]::OutputEncoding = [Text.Encoding]::UTF8; "+script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("powershell: %v: %s", err, out)
	}
	return strings.TrimSuffix(string(out), "\r\n")
}

func open(t *testing.T) Clipboard {
	t.Helper()
	c, err := Open("auto")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func next(t *testing.T, c Clipboard, want string, ok func(Change) bool) Change {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ch := <-c.Changes():
			if ok(ch) {
				return ch
			}
			t.Logf("other change: %+v", ch)
		case <-timeout:
			t.Fatalf("no change: %s", want)
		}
	}
}

func TestSeesCopies(t *testing.T) {
	c := open(t)
	powershell(t, `Set-Clipboard "two`+"`r`n"+`lines é 😀"`)
	ch := next(t, c, "text", func(ch Change) bool { return ch.HasText })
	if ch.Text != "two\nlines é 😀" {
		t.Errorf("got %q", ch.Text)
	}
	powershell(t, `Add-Type -AssemblyName System.Windows.Forms; [Windows.Forms.Clipboard]::Clear()`)
	next(t, c, "cleared", func(ch Change) bool { return !ch.HasText && !ch.Own && ch.Err == nil })

	powershell(t, `Set-Clipboard -Path $env:windir`)
	ch = next(t, c, "files", func(ch Change) bool { return slices.Contains(ch.Types, "CF_HDROP") })
	if ch.HasText || ch.Own || ch.Err != nil {
		t.Errorf("copied files: got %+v", ch)
	}
}

func TestGivesTextAtPaste(t *testing.T) {
	c := open(t)
	var reads atomic.Int32
	if err := c.Offer(func() (string, error) {
		reads.Add(1)
		time.Sleep(time.Second)
		return "from another\ncomputer", nil
	}); err != nil {
		t.Fatal(err)
	}
	next(t, c, "own content", func(ch Change) bool { return ch.Own })
	if n := reads.Load(); n != 0 {
		t.Errorf("the text was read %d times before a paste", n)
	}
	if got := powershell(t, `[Console]::Write((Get-Clipboard -Raw))`); got != "from another\r\ncomputer" {
		t.Errorf("pasted %q", got)
	}
	if reads.Load() == 0 {
		t.Error("the text was not read at paste")
	}

	if err := c.Withdraw(); err != nil {
		t.Fatal(err)
	}
	if got := powershell(t, `[Console]::Write((Get-Clipboard -Raw))`); got != "" {
		t.Errorf("pasted %q after Withdraw", got)
	}
	select {
	case ch := <-c.Changes():
		if !ch.Own {
			t.Errorf("Withdraw was reported as %+v", ch)
		}
	case <-time.After(5 * time.Second):
		t.Error("Withdraw was not reported")
	}
}

func TestLocalCopyWins(t *testing.T) {
	c := open(t)
	c.Offer(func() (string, error) { return "", errors.New("the other computer is off") })
	if got := powershell(t, `[Console]::Write((Get-Clipboard -Raw))`); got != "" {
		t.Errorf("a failed read pasted %q", got)
	}
	if got := powershell(t, `Set-Clipboard local; [Console]::Write((Get-Clipboard -Raw))`); got != "local" {
		t.Errorf("pasted %q", got)
	}
	next(t, c, "local copy", func(ch Change) bool { return ch.Text == "local" })
	// Withdraw must not remove what another application copied.
	if err := c.Withdraw(); err != nil {
		t.Fatal(err)
	}
	if got := powershell(t, `[Console]::Write((Get-Clipboard -Raw))`); got != "local" {
		t.Errorf("pasted %q after Withdraw", got)
	}
}

func TestLargeText(t *testing.T) {
	c := open(t)
	want := strings.Repeat("0123456789abcdef", 50<<20/16)
	c.Offer(func() (string, error) { return want, nil })
	if got := powershell(t, `[Console]::Write((Get-Clipboard -Raw).Length)`); got != fmt.Sprint(len(want)) {
		t.Errorf("pasted %s characters, want %d", got, len(want))
	}
}
