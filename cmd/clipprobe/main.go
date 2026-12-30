// Command clipprobe tests if a background process can watch and set the
// clipboard on this desktop.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/jenga201/SeamlessClipboard/internal/clip"
)

const usage = `Usage: clipprobe [flags] <command>

  test         check both directions, step by step
  watch        print each clipboard change until Ctrl+C
  set <text>   put text on the clipboard and serve it until Ctrl+C; prints each
               time an application asks for it. Use "" for no text

The content of the clipboard is never printed, only its size and formats.

Flags:
`

func main() {
	backend := flag.String("backend", "auto", "auto, or on Linux wayland or x11")
	delay := flag.Duration("delay", 0, "wait this long before giving text to an application, like a slow network")
	repeat := flag.Int("repeat", 1, "with set: offer the text this many times over, to test large text")
	html := flag.String("html", "", "with set: also offer this formatted text")
	image := flag.String("image", "", "with set: also offer this PNG file")
	save := flag.String("save", "", "with watch: write the content of each change to this folder")
	flag.Usage = func() {
		fmt.Fprint(os.Stderr, usage)
		flag.PrintDefaults()
	}
	flag.Parse()
	var run func(clip.Clipboard) error
	switch cmd := flag.Arg(0); {
	case cmd == "test" && flag.NArg() == 1:
		run = test
	case cmd == "watch" && flag.NArg() == 1:
		run = func(c clip.Clipboard) error { return watch(c, *save) }
	case cmd == "set" && flag.NArg() == 2:
		run = func(c clip.Clipboard) error {
			content := map[string][]byte{
				clip.Text: []byte(strings.Repeat(flag.Arg(1), *repeat)),
				clip.HTML: []byte(*html),
			}
			if *image != "" {
				var err error
				if content[clip.PNG], err = os.ReadFile(*image); err != nil {
					return err
				}
			}
			if err := c.Offer(serve(content, *delay)); err != nil {
				return err
			}
			return watch(c, "")
		}
	default:
		flag.Usage()
		os.Exit(2)
	}
	if runtime.GOOS == "linux" {
		fmt.Printf("session  %s, %s\n", env("XDG_CURRENT_DESKTOP"), env("XDG_SESSION_TYPE"))
	}
	c, err := clip.Open(*backend)
	if err == nil {
		fmt.Printf("backend  %s\n", c.Name())
		err = run(c)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "FAILED:", err)
		os.Exit(1)
	}
}

func env(name string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return name + " not set"
}

// serve gives content when an application asks for it, and prints the request.
func serve(content map[string][]byte, delay time.Duration) clip.Offer {
	o := clip.Offer{Read: func(format string, w io.Writer) error {
		log("an application asked for " + format)
		time.Sleep(delay)
		_, err := w.Write(content[format])
		return err
	}}
	for _, f := range clip.Formats {
		if len(content[f]) > 0 {
			o.Formats = append(o.Formats, f)
		}
	}
	return o
}

func log(line string) {
	fmt.Printf("%s  %s\n", time.Now().Format("15:04:05.000"), line)
}

func watch(c clip.Clipboard, save string) error {
	for ch := range c.Changes() {
		if save != "" {
			for f, data := range ch.Data {
				if err := os.WriteFile(filepath.Join(save, filepath.Base(f)), data, 0o600); err != nil {
					return err
				}
			}
		}
		log(describe(ch))
	}
	return c.Err()
}

func describe(ch clip.Change) string {
	formats := " [" + strings.Join(ch.Types, ", ") + "]"
	switch {
	case ch.Err != nil:
		return "changed, not readable: " + ch.Err.Error() + formats
	case ch.Own:
		return "own content"
	case len(ch.Types) == 0:
		return "empty"
	case len(ch.Data) == 0:
		return "changed, nothing to share" + formats
	}
	line := "changed"
	for _, f := range clip.Formats {
		if data, ok := ch.Data[f]; ok {
			line += fmt.Sprintf(", %d bytes of %s", len(data), f)
		}
	}
	return line + formats
}

func test(c clip.Clipboard) error {
	fmt.Print("\n1. Copy some text in any application (60 seconds).\n")
	if err := wait(c, 60*time.Second, func(ch clip.Change) bool {
		return len(ch.Data[clip.Text]) > 0
	}); err != nil {
		return fmt.Errorf("no copied text was seen: %w", err)
	}
	fmt.Println("   OK: the copy was seen from the background.")

	text := "Seamless Clipboard test " + time.Now().Format("15:04:05")
	if err := c.Offer(serve(map[string][]byte{clip.Text: []byte(text)}, 0)); err != nil {
		return err
	}
	if err := wait(c, 5*time.Second, func(ch clip.Change) bool { return ch.Own }); err != nil {
		return fmt.Errorf("the clipboard did not take the text: %w", err)
	}
	fmt.Printf("\n2. Paste in any application. You must see: %s\n", text)
	fmt.Println("   Press Ctrl+C when you are done.")
	return watch(c, "")
}

func wait(c clip.Clipboard, d time.Duration, want func(clip.Change) bool) error {
	timeout := time.After(d)
	for {
		select {
		case ch, ok := <-c.Changes():
			if !ok {
				return c.Err()
			}
			fmt.Println("   " + describe(ch))
			if want(ch) {
				return nil
			}
		case <-timeout:
			return fmt.Errorf("nothing after %s", d)
		}
	}
}
