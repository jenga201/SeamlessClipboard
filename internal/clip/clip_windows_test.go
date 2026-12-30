package clip

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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
	ch := next(t, c, "text", func(ch Change) bool { return ch.Data[Text] != nil })
	if string(ch.Data[Text]) != "two\nlines é 😀" {
		t.Errorf("got %q", ch.Data[Text])
	}
	powershell(t, `Add-Type -AssemblyName System.Windows.Forms; [Windows.Forms.Clipboard]::Clear()`)
	next(t, c, "cleared", func(ch Change) bool { return len(ch.Data) == 0 && !ch.Own && ch.Err == nil })

	powershell(t, `Set-Clipboard -Path $env:windir`)
	ch = next(t, c, "files", func(ch Change) bool { return slices.Contains(ch.Types, "CF_HDROP") })
	if len(ch.Data) > 0 || ch.Own || ch.Err != nil {
		t.Errorf("copied files: got %+v", ch)
	}
}

func TestGivesTextAtPaste(t *testing.T) {
	c := open(t)
	var reads atomic.Int32
	if err := c.Offer(Offer{Formats: []string{Text}, Read: func(_ string, w io.Writer) error {
		reads.Add(1)
		time.Sleep(time.Second)
		_, err := io.WriteString(w, "from another\ncomputer")
		return err
	}}); err != nil {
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
	c.Offer(Offer{Formats: []string{Text}, Read: func(string, io.Writer) error {
		return errors.New("the other computer is off")
	}})
	if got := powershell(t, `[Console]::Write((Get-Clipboard -Raw))`); got != "" {
		t.Errorf("a failed read pasted %q", got)
	}
	if got := powershell(t, `Set-Clipboard local; [Console]::Write((Get-Clipboard -Raw))`); got != "local" {
		t.Errorf("pasted %q", got)
	}
	next(t, c, "local copy", func(ch Change) bool { return string(ch.Data[Text]) == "local" })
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
	c.Offer(give(map[string][]byte{Text: []byte(want)}))
	if got := powershell(t, `[Console]::Write((Get-Clipboard -Raw).Length)`); got != fmt.Sprint(len(want)) {
		t.Errorf("pasted %s characters, want %d", got, len(want))
	}
}

// give offers content that is here already.
func give(data map[string][]byte) Offer {
	o := Offer{Read: func(format string, w io.Writer) error {
		_, err := w.Write(data[format])
		return err
	}}
	for f := range data {
		o.Formats = append(o.Formats, f)
	}
	return o
}

const forms = `Add-Type -AssemblyName System.Windows.Forms, System.Drawing; `

func TestSeesImages(t *testing.T) {
	c := open(t)
	// 24 bits, as a bitmap without a PNG.
	powershell(t, forms+`$b = New-Object Drawing.Bitmap 3, 2, ([Drawing.Imaging.PixelFormat]::Format24bppRgb)
		$b.SetPixel(0, 0, [Drawing.Color]::Red); $b.SetPixel(2, 1, [Drawing.Color]::Blue); [Windows.Forms.Clipboard]::SetImage($b)`)
	ch := next(t, c, "bitmap", func(ch Change) bool { return ch.Data[PNG] != nil })
	img, err := decodeImage(ch.Data[PNG])
	if err != nil {
		t.Fatal(err)
	}
	want := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	for i := 3; i < len(want.Pix); i += 4 {
		want.Pix[i] = 255
	}
	want.Pix[0], want.Pix[len(want.Pix)-2] = 255, 255
	if !bytes.Equal(img.Pix, want.Pix) {
		t.Errorf("formats %v, pixels %v, want %v", ch.Types, img.Pix, want.Pix)
	}

	// A PNG with transparency.
	file, _ := encodePNG(testImage(20, 10, true))
	path := filepath.Join(t.TempDir(), "in.png")
	os.WriteFile(path, file, 0o600)
	powershell(t, forms+`$d = New-Object Windows.Forms.DataObject
		$d.SetData('PNG', $false, [IO.MemoryStream][IO.File]::ReadAllBytes('`+path+`')); [Windows.Forms.Clipboard]::SetDataObject($d, $true)`)
	ch = next(t, c, "PNG", func(ch Change) bool { return ch.Data[PNG] != nil })
	if !SameImage(ch.Data[PNG], file) {
		t.Error("the PNG changed")
	}
}

func TestGivesImages(t *testing.T) {
	c := open(t)
	dir := t.TempDir()
	for _, transparent := range []bool{false, true} {
		img := testImage(20, 10, transparent)
		file, _ := encodePNG(img)
		c.Offer(give(map[string][]byte{PNG: file}))
		out := filepath.Join(dir, "out.png")
		got := powershell(t, forms+`$s = [Windows.Forms.Clipboard]::GetData('PNG'); [IO.File]::WriteAllBytes('`+out+`', $s.ToArray())
			$i = [Windows.Forms.Clipboard]::GetImage(); $i.Save('`+out+`.old.png')
			Add-Type -AssemblyName PresentationCore; $w = [Windows.Clipboard]::GetImage(); [Console]::Write("$($i.Size) $($w.PixelWidth)x$($w.PixelHeight)")`)
		if got != "{Width=20, Height=10} 20x10" {
			t.Errorf("image: %s", got)
		}
		if b, _ := os.ReadFile(out); !bytes.HasPrefix(b, file) {
			t.Error("the PNG changed")
		}
		// Old applications get the image on white.
		old, err := os.ReadFile(out + ".old.png")
		if err != nil {
			t.Fatal(err)
		}
		want, _ := decodeDIB(encodeDIB(img, false), -1)
		wantFile, _ := encodePNG(want)
		if !SameImage(old, wantFile) {
			o, _ := decodeImage(old)
			t.Errorf("transparent %v: the bitmap changed: %v, want %v, from %v", transparent, o.Pix[:16], want.Pix[:16], img.Pix[:16])
		}
		// Read the new bitmap type as another application does.
		powershell(t, `Add-Type -TypeDefinition '
using System; using System.Runtime.InteropServices;
public class C {
	[DllImport("user32.dll")] static extern bool OpenClipboard(IntPtr h);
	[DllImport("user32.dll")] static extern bool CloseClipboard();
	[DllImport("user32.dll")] static extern IntPtr GetClipboardData(uint f);
	[DllImport("kernel32.dll")] static extern IntPtr GlobalLock(IntPtr h);
	[DllImport("kernel32.dll")] static extern bool GlobalUnlock(IntPtr h);
	[DllImport("kernel32.dll")] static extern UIntPtr GlobalSize(IntPtr h);
	public static void Save(uint f, string path) {
		OpenClipboard(IntPtr.Zero); IntPtr h = GetClipboardData(f); byte[] b = new byte[(int)GlobalSize(h)];
		Marshal.Copy(GlobalLock(h), b, 0, b.Length); GlobalUnlock(h); CloseClipboard(); System.IO.File.WriteAllBytes(path, b);
	}
}'; [C]::Save(17, '`+out+`.v5')`)
		b, _ := os.ReadFile(out + ".v5")
		if v5, err := decodeDIB(b, -1); err != nil || !bytes.Equal(v5.Pix, img.Pix) {
			t.Errorf("transparent %v: the new bitmap type changed, %v", transparent, err)
		}
	}
}

func TestFormattedText(t *testing.T) {
	c := open(t)
	powershell(t, forms+`$d = New-Object Windows.Forms.DataObject
		$h = "Version:0.9`+"`r`n"+`StartHTML:00000097`+"`r`n"+`EndHTML:00000170`+"`r`n"+`StartFragment:00000131`+"`r`n"+`EndFragment:00000134`+"`r`n"+`"
		$d.SetText('plain'); $d.SetText('{\rtf1 \b bold}', 'Rtf')
		$d.SetText($h + '<html><body><!--StartFragment--><b>bold</b><!--EndFragment--></body></html>', 'Html')
		[Windows.Forms.Clipboard]::SetDataObject($d, $true)`)
	ch := next(t, c, "formatted text", func(ch Change) bool { return ch.Data[HTML] != nil })
	if !strings.Contains(string(ch.Data[HTML]), "<b>bold</b>") || string(ch.Data[RTF]) != `{\rtf1 \b bold}` || string(ch.Data[Text]) != "plain" {
		t.Errorf("got %q", ch.Data)
	}

	c.Offer(give(map[string][]byte{Text: []byte("plain é"), HTML: normalizeHTML([]byte("<b>é</b>")), RTF: []byte(`{\rtf1 x}`)}))
	got := powershell(t, forms+`$c = [Windows.Forms.Clipboard]; $h = [Text.Encoding]::UTF8.GetString([Text.Encoding]::Default.GetBytes($c::GetText('Html'))) # .NET reads it in a wrong way
		[Console]::Write($h + '|' + $c::GetText('Rtf') + '|' + $c::GetText())`)
	if !strings.Contains(got, fragmentStart+htmlCharset+"<b>é</b>"+fragmentEnd) || !strings.HasSuffix(got, `|{\rtf1 x}|plain é`) {
		t.Errorf("pasted %q", got)
	}
}

func TestSlowStaysOutOfHistory(t *testing.T) {
	c := open(t)
	for _, slow := range []bool{false, true} {
		o := give(map[string][]byte{Text: []byte("x")})
		o.Slow = slow
		c.Offer(o)
		got := powershell(t, forms+`[Console]::Write([Windows.Forms.Clipboard]::GetDataObject().GetFormats() -contains 'CanIncludeInClipboardHistory')`)
		if got != map[bool]string{false: "False", true: "True"}[slow] {
			t.Errorf("slow %v: excluded %s", slow, got)
		}
	}
}
