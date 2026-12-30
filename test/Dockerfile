# Desktops to test against. BASE selects the Ubuntu release.
ARG BASE=ubuntu:24.04
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/ ./cmd/...

FROM $BASE
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    dbus dbus-bin gnome-shell kwin-wayland libcap2-bin python3-dbusmock sway \
    wl-clipboard xclip xvfb xwayland \
 && rm -rf /var/lib/apt/lists/*
# KWin asks for a capability that containers do not have. It runs without it.
RUN setcap -r /usr/bin/kwin_wayland \
 && useradd -m tester && install -d -o tester -m 700 /run/tester && install -d /run/dbus
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/ /usr/local/bin/
COPY test/*.sh test/*.py /test/
ENV XDG_RUNTIME_DIR=/run/tester
ENTRYPOINT ["/test/entrypoint.sh"]
