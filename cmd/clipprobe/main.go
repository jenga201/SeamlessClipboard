// Command clipprobe tests if a background process can watch and set the
// clipboard on this Linux desktop.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jenga201/SeamlessClipboard/internal/clip"
)

const usage = `Usage: clipprobe [flags] <command>

  test         check both directions, step by step
  watch        print each clipboard change until Ctrl+C
  set <text>   put text on the clipboard and serve it until Ctrl+C; prints each
               time an application asks for the text

The content of the clipboard is never printed, only its size and formats.

Flags:
`

func main() {
	backend := flag.String("backend", "auto", "auto, wayland or x11")
	delay := flag.Duration("delay", 0, "wait this long before giving text to an application, like a slow network")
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
		run = watch
	case cmd == "set" && flag.NArg() == 2:
		run = func(c clip.Clipboard) error {
			if err := c.Offer(serve(flag.Arg(1), *delay)); err != nil {
				return err
			}
			return watch(c)
		}
	default:
		flag.Usage()
		os.Exit(2)
	}
	fmt.Printf("session  %s, %s\n", env("XDG_CURRENT_DESKTOP"), env("XDG_SESSION_TYPE"))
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

// serve gives text when an application asks for it, and prints the request.
func serve(text string, delay time.Duration) func() (string, error) {
	return func() (string, error) {
		log("an application asked for the text")
		time.Sleep(delay)
		return text, nil
	}
}

func log(line string) {
	fmt.Printf("%s  %s\n", time.Now().Format("15:04:05.000"), line)
}

func watch(c clip.Clipboard) error {
	for ch := range c.Changes() {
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
	}
	return fmt.Sprintf("changed, %d bytes of text%s", len(ch.Text), formats)
}

func test(c clip.Clipboard) error {
	fmt.Print("\n1. Copy some text in any application (60 seconds).\n")
	// The content from before the start may arrive first. Skip it.
	settle := time.After(500 * time.Millisecond)
	for settled := false; !settled; {
		select {
		case _, ok := <-c.Changes():
			if !ok {
				return c.Err()
			}
		case <-settle:
			settled = true
		}
	}
	if err := wait(c, 60*time.Second, func(ch clip.Change) bool {
		return ch.Text != "" && ch.Err == nil
	}); err != nil {
		return fmt.Errorf("no copied text was seen: %w", err)
	}
	fmt.Println("   OK: the copy was seen from the background.")

	text := "Seamless Clipboard test " + time.Now().Format("15:04:05")
	if err := c.Offer(serve(text, 0)); err != nil {
		return err
	}
	if err := wait(c, 5*time.Second, func(ch clip.Change) bool { return ch.Own }); err != nil {
		return fmt.Errorf("the clipboard did not take the text: %w", err)
	}
	fmt.Printf("\n2. Paste in any application. You must see: %s\n", text)
	fmt.Println("   Press Ctrl+C when you are done.")
	return watch(c)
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
