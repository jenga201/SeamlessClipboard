# Seamless Clipboard

Copy on one computer, paste on another, with nothing to click. For Windows and Linux.

**Status:** early. The only thing here is `clipprobe`, a test that shows if a background process can watch and set
the clipboard on a Linux desktop. Nothing is sent over the network yet.

## clipprobe

Build it with Docker:

```
docker run --rm -u $(id -u):$(id -g) -e HOME=/tmp -e CGO_ENABLED=0 -v "$PWD":/src -w /src \
    golang:1.27-alpine go build -trimpath -o bin/clipprobe ./cmd/clipprobe
```

`bin/clipprobe` has no dependencies. Run it in a terminal on the desktop to test:

| Command | What it does |
|---|---|
| `clipprobe test` | Checks both directions, step by step. It replaces the content of the clipboard. |
| `clipprobe watch` | Prints each clipboard change |
| `clipprobe set <text>` | Offers text, and prints each time an application asks for it |

It never prints the content of the clipboard, only its size and formats. It handles plain text only.

## Desktops

`test/run.sh` tests `clipprobe` on headless desktops in Docker, on Ubuntu 24.04 and 26.04. All pass:

| Desktop | How it works |
|---|---|
| X11 | XFixes |
| Sway 1.9, KDE Plasma 5.27 | `wlr-data-control-unstable-v1` |
| Sway 1.11, KDE Plasma 6.6 | `ext-data-control-v1` |
| GNOME 46 and 50 on Wayland | XFixes through Xwayland. GNOME has no data-control protocol. |

On GNOME, the test copies and pastes through the shell, not through an application window.

## Content that is fetched at paste time

A program can offer content without having it, and get it when an application pastes. Some desktops ask for the
content as soon as it is offered, without a paste:

- **GNOME** keeps a copy of text up to 4 MB, or else of an image up to 200 MB.
- **KDE's clipboard history** (Klipper) reads text. It ignores images by default.

## Local copy and paste

The tests also check that copy and paste between local applications works while `clipprobe` runs, and after it
crashes. If it crashes while its own text is on the clipboard, GNOME keeps that text. On the other desktops the
clipboard is empty until the next copy.
