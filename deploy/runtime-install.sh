#!/bin/sh
# Pins for the shared runtime image (linux/amd64 and linux/arm64).
# URL artifacts are checked with SHA256.
# Apt packages are pinned to the bookworm versions current on 12 November 2026.
# The computer packages were pinned to bookworm on 4 December 2026.
# Chromium and dbus-x11 follow the security pocket, which replaces the copy in main.
# Their dependencies follow that snapshot of the Debian archive and are not
# hashed one by one. The script fails closed if a checksum or a pin does not match.
set -eu

raw_arch="${TARGETARCH:-$(dpkg --print-architecture 2>/dev/null || uname -m)}"
case "$raw_arch" in
  amd64|x86_64)
    arch=amd64
    node_arch=x64
    node_sum=1866b4e5a0116e006cdffd40c32980429760613406df18fa5e8900efd0a662cd
    go_sum=7226736c2339719cda28fbf3a54d71aa63bcefe376e98cef00034268dab24840
    gh_sum=98cb101ad87dbbd3f6b2f2bfcbd43197ccd07643140121d8a9cfaa91eadbc24e
    doctl_sum=7027c4cc2738421d5d4391e2f1646bc773de08844cf78fd8c81ae1506fffa172
    ;;
  arm64|aarch64)
    arch=arm64
    node_arch=arm64
    node_sum=445cbe20f8dd106dabd470c81bcb0f7758684dac81dc2b68dffcb8af6de927b5
    go_sum=3392582988a273a87ab5043ee1b2c9c17a2c3c00580bf9326c47a2e0aaaeac92
    gh_sum=cb34cefc6f4e77b90731374a2b737516bb8f3033c6ca46aa949e5344f68069e3
    doctl_sum=bf07866c4c8ac21e9a49e86b98ed744dff19d749fdef4cf24fa549fd66fcbcfc
    ;;
  *)
    printf 'runtime-install: unsupported architecture: %s (expected amd64 or arm64)\n' "$raw_arch" >&2
    exit 1
    ;;
esac

apt-get update
apt-get install -y --no-install-recommends \
  ca-certificates='20250419~deb12u2' \
  curl='7.88.1-10+deb12u15' \
  git='1:2.39.5-0+deb12u3' \
  ripgrep='13.0.0-4+b2' \
  build-essential='12.9' \
  xvfb='2:21.1.7-3+deb12u12' \
  openbox='3.6.1-10' \
  xterm='379-1' \
  dbus-x11='1.14.10-1~deb12u2' \
  xfce4-session='4.18.1-1' \
  xfce4-settings='4.18.2-1' \
  xfce4-panel='4.18.2-1' \
  xfdesktop4='4.18.1-1' \
  xfwm4='4.18.0-1' \
  thunar='4.18.4-1' \
  xfce4-terminal='1.0.4-1' \
  chromium='156.0.8078.149-1~deb12u1' \
  chromium-common='156.0.8078.149-1~deb12u1' \
  fonts-liberation='1:1.07.4-11'
rm -rf /var/lib/apt/lists/*

install_tarball() {
  url=$1
  sum=$2
  file=$3
  curl -fsSL --retry 3 -o "$file" "$url"
  echo "$sum  $file" | sha256sum -c -
}

mkdir -p /opt/castbot/libexec /opt /usr/local

install_tarball \
  "https://nodejs.org/dist/v26.15.1/node-v26.15.1-linux-${node_arch}.tar.gz" \
  "$node_sum" \
  /tmp/node.tgz
tar -xzf /tmp/node.tgz -C /opt
rm -rf /opt/node
mv "/opt/node-v26.15.1-linux-${node_arch}" /opt/node
rm -f /tmp/node.tgz

install_tarball \
  "https://go.dev/dl/go1.27.4.linux-${arch}.tar.gz" \
  "$go_sum" \
  /tmp/go.tgz
rm -rf /usr/local/go
tar -xzf /tmp/go.tgz -C /usr/local
rm -f /tmp/go.tgz

install_tarball \
  "https://github.com/cli/cli/releases/download/v2.104.0/gh_2.104.0_linux_${arch}.tar.gz" \
  "$gh_sum" \
  /tmp/gh.tgz
tar -xzf /tmp/gh.tgz -C /tmp
install -m 0755 "/tmp/gh_2.104.0_linux_${arch}/bin/gh" /opt/castbot/libexec/gh
rm -rf /tmp/gh.tgz "/tmp/gh_2.104.0_linux_${arch}"

install_tarball \
  "https://github.com/digitalocean/doctl/releases/download/v2.4.0/doctl-2.4.0-linux-${arch}.tar.gz" \
  "$doctl_sum" \
  /tmp/doctl.tgz
tar -xzf /tmp/doctl.tgz -C /tmp
install -m 0755 /tmp/doctl /opt/castbot/libexec/doctl
rm -f /tmp/doctl.tgz /tmp/doctl

chmod -R a+rX /opt/node /usr/local/go /opt/castbot
