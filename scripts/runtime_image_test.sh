#!/usr/bin/env bash
# Exercise scripts/runtime-image.sh without a registry.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
script="$root/scripts/runtime-image.sh"
if [[ -x /usr/local/go/bin/go ]]; then
  export PATH="/usr/local/go/bin:$PATH"
fi

fail() {
  printf 'FAIL %s\n' "$*" >&2
  exit 1
}

bash -n "$script"
command -v go >/dev/null 2>&1 || fail "go is missing"
command -v git >/dev/null 2>&1 || fail "git is missing"

grep -F 'Dockerfile deploy go.mod go.sum cmd/castlet cmd/castbot-guest cmd/cast-standin cmd/castbot-toolrun internal/castlet' "$script" >/dev/null || fail "fixed inputs"
grep -F 'Dockerfile deploy go.mod go.sum cmd/castlet cmd/castbot-guest cmd/cast-standin cmd/castbot-toolrun internal/castlet' "$root/scripts/deploy.sh" >/dev/null || fail "deploy inputs differ"

hdr=$(mktemp)
printf '%s\n' 'Link: </v2/scott/castbot-runtime/tags/list?n=100&last=abc>; rel="next"' >"$hdr"
page=$(
  # shellcheck disable=SC1090
  source "$script"
  next_page "$hdr"
)
[[ "$page" == "/v2/scott/castbot-runtime/tags/list?n=100&last=abc" ]] || fail "relative link"
printf '%s\n' 'Link: <https://ghcr.io/v2/scott/castbot-runtime/tags/list?n=100>; rel="next"' >"$hdr"
page=$(
  # shellcheck disable=SC1090
  source "$script"
  next_page "$hdr"
)
[[ "$page" == "https://ghcr.io/v2/scott/castbot-runtime/tags/list?n=100" ]] || fail "absolute link"
rm -f "$hdr"

commit_at() {
  local repo=$1 when=$2 msg=$3
  git -C "$repo" add -A
  GIT_AUTHOR_DATE="$when" GIT_COMMITTER_DATE="$when" \
    git -C "$repo" -c user.email=test@example.com -c user.name=Test \
    commit -q -m "$msg"
  git -C "$repo" rev-parse HEAD
}

seed_repo() {
  local repo=$1
  git init -q -b main "$repo"
  mkdir -p "$repo/cmd/castlet" "$repo/cmd/castbot-guest" "$repo/cmd/cast-standin" "$repo/internal/castlet" "$repo/deploy"
  printf 'module example.com/castbot\n\ngo 1.27.5\n' >"$repo/go.mod"
  printf 'FROM scratch\n# one\n' >"$repo/Dockerfile"
  printf 'package main\n\nfunc main() {}\n' >"$repo/cmd/castlet/main.go"
  printf 'package main\n\nfunc main() {}\n' >"$repo/cmd/castbot-guest/main.go"
  printf 'package main\n\nfunc main() {}\n' >"$repo/cmd/cast-standin/main.go"
  printf 'package castlet\n' >"$repo/internal/castlet/doc.go"
  printf 'pin\n' >"$repo/deploy/pin.txt"
}

select_ref() {
  local repo=$1 tags=$2 sha=$3
  CASTBOT_RUNTIME_REPO="$repo" \
    CASTBOT_RUNTIME_TAGS_FILE="$tags" \
    CASTBOT_RUNTIME_REGISTRY=example.invalid/castbot-runtime \
    bash "$script" select "$sha"
}

repo=$(mktemp -d)
seed_repo "$repo"
old=$(commit_at "$repo" '2020-01-01T00:00:00Z' 'base')
printf 'package castlet\n\nimport "testing"\n\nfunc TestMarker(t *testing.T) {}\n' >"$repo/internal/castlet/doc_test.go"
printf 'notes\n' >"$repo/README"
head=$(commit_at "$repo" '2020-06-01T00:00:00Z' 'readme')
git -C "$repo" checkout -q -b side "$old"
printf 'FROM scratch\n# two\n' >"$repo/Dockerfile"
mid=$(commit_at "$repo" '2021-01-01T00:00:00Z' 'dockerfile')
git -C "$repo" checkout -q main

tags=$(mktemp)
printf '%s\n' "$old" "$mid" >"$tags"
got=$(select_ref "$repo" "$tags" "$head")
[[ "$got" == "example.invalid/castbot-runtime:${old}" ]] || fail "newer image inputs differ: $got"

printf '%s\n' "$old" "$head" >"$tags"
got=$(select_ref "$repo" "$tags" "$head")
[[ "$got" == "example.invalid/castbot-runtime:${head}" ]] || fail "exact tag: $got"

mkdir -p "$repo/cmd/castbot-toolrun"
printf 'package main\n\nfunc main() {}\n' >"$repo/cmd/castbot-toolrun/main.go"
helper=$(commit_at "$repo" '2020-07-01T00:00:00Z' 'helper')
printf '%s\n' "$old" >"$tags"
set +e
got=$(select_ref "$repo" "$tags" "$helper" 2>/tmp/castbot-runtime-image.err)
code=$?
set -e
[[ "$code" -eq 1 ]] || fail "helper change should miss, code $code"
[[ -z "$got" ]] || fail "helper change printed $got"
[[ ! -s /tmp/castbot-runtime-image.err ]] || fail "helper change wrote an error"
git -C "$repo" checkout -q main

git -C "$repo" config uploadpack.allowReachableSHA1InWant true
shallow=$(mktemp -d)
git clone -q --depth 1 "file://${repo}" "$shallow"
if git -C "$shallow" cat-file -e "${old}^{commit}" 2>/dev/null; then
  fail "shallow clone already has the image commit"
fi
printf '%s\n' "$old" >"$tags"
got=$(select_ref "$shallow" "$tags" "$head")
[[ "$got" == "example.invalid/castbot-runtime:${old}" ]] || fail "shallow fetch: $got"
rm -rf "$shallow"

printf 'package main\n\nimport _ "example.com/castbot/internal/guestwrap"\n\nfunc main() {}\n' >"$repo/cmd/castlet/main.go"
mkdir -p "$repo/internal/guestwrap"
printf 'package guestwrap\n\nconst Marker = 1\n' >"$repo/internal/guestwrap/doc.go"
changed=$(commit_at "$repo" '2022-01-01T00:00:00Z' 'guest import')
printf '%s\n' "$old" >"$tags"
set +e
got=$(select_ref "$repo" "$tags" "$changed" 2>/tmp/castbot-runtime-image.err)
code=$?
set -e
[[ "$code" -eq 1 ]] || fail "guest change should miss, code $code"
[[ -z "$got" ]] || fail "guest change printed $got"
[[ ! -s /tmp/castbot-runtime-image.err ]] || fail "guest change wrote an error"

set +e
bash "$script" select abc >/tmp/castbot-runtime-image.out 2>/tmp/castbot-runtime-image.err
code=$?
set -e
[[ "$code" -eq 1 ]] || fail "bad sha code"
grep -q '40 hex' /tmp/castbot-runtime-image.err || fail "bad sha message"

stub=$(mktemp -d)
cat >"$stub/curl" <<'EOF'
#!/bin/sh
printf '403'
EOF
chmod 0755 "$stub/curl"
set +e
got=$(PATH="$stub:$PATH" CASTBOT_RUNTIME_REPO="$repo" CASTBOT_RUNTIME_REGISTRY=ghcr.io/scott/castbot-runtime bash "$script" select "$head" 2>/tmp/castbot-runtime-image.err)
code=$?
set -e
[[ "$code" -eq 1 ]] || fail "denied registry code $code"
[[ -z "$got" ]] || fail "denied registry printed $got"
[[ ! -s /tmp/castbot-runtime-image.err ]] || fail "denied registry wrote an error"
printf '%s\n' '#!/bin/sh' 'exit 1' >"$stub/curl"
set +e
PATH="$stub:$PATH" \
  CASTBOT_RUNTIME_REPO="$repo" \
  CASTBOT_RUNTIME_REGISTRY=ghcr.io/scott/castbot-runtime \
  bash "$script" select "$head" >/tmp/castbot-runtime-image.out 2>/tmp/castbot-runtime-image.err
code=$?
set -e
[[ "$code" -eq 1 ]] || fail "curl failure code"
grep -q 'could not reach the runtime image registry' /tmp/castbot-runtime-image.err || fail "curl failure message"

# Verify multi-arch Dockerfile, deploy/runtime-install.sh, workflow, and build subcommand.
sh -n "$root/deploy/runtime-install.sh"
grep -F -q -- "FROM --platform=\$BUILDPLATFORM golang:1.27.5 AS gobuild" "$root/Dockerfile" || fail "dockerfile buildplatform"
grep -q '^ARG TARGETARCH$' "$root/Dockerfile" || fail "dockerfile targetarch"
grep -F -q -- "TARGETARCH=\"\${TARGETARCH}\" sh /tmp/runtime-install.sh" "$root/Dockerfile" || fail "dockerfile runtime-install targetarch"
grep -q 'docker/setup-qemu-action@[0-9a-f]\{40\}' "$root/.github/workflows/runtime-image.yml" || fail "workflow qemu pin"
grep -q 'docker/setup-buildx-action@[0-9a-f]\{40\}' "$root/.github/workflows/runtime-image.yml" || fail "workflow buildx pin"
grep -q 'linux/amd64,linux/arm64' "$root/.github/workflows/runtime-image.yml" || fail "workflow multi-arch platforms"

set +e
TARGETARCH=riscv64 sh "$root/deploy/runtime-install.sh" >/tmp/castbot-runtime-image.out 2>/tmp/castbot-runtime-image.err
code=$?
set -e
[[ "$code" -ne 0 ]] || fail "unsupported arch should fail"
grep -q 'unsupported architecture: riscv64' /tmp/castbot-runtime-image.err || fail "unsupported arch message"

docker_log=$(mktemp)
cat >"$stub/docker" <<'EOF'
#!/bin/sh
printf '%s\n' "$*" >> "$CASTBOT_DOCKER_LOG"
EOF
chmod 0755 "$stub/docker"

PATH="$stub:$PATH" \
  CASTBOT_DOCKER_LOG="$docker_log" \
  CASTBOT_RUNTIME_REPO="$repo" \
  CASTBOT_RUNTIME_REGISTRY=ghcr.io/scott/castbot-runtime \
  bash "$script" build --push --revision "$head"
grep -F -q "buildx build --platform linux/amd64,linux/arm64 --target runtime --label org.opencontainers.image.source=https://github.com/scott/castbot --label org.opencontainers.image.title=castbot-runtime --label org.opencontainers.image.revision=${head} -t ghcr.io/scott/castbot-runtime:${head} --push ${repo}" "$docker_log" || fail "build --push args: $(cat "$docker_log")"

: >"$docker_log"
PATH="$stub:$PATH" \
  CASTBOT_DOCKER_LOG="$docker_log" \
  CASTBOT_RUNTIME_REPO="$repo" \
  bash "$script" build --tag castbot-runtime:dev --revision "$head"
grep -F -q "build --target runtime --label org.opencontainers.image.source=https://github.com/scott/castbot --label org.opencontainers.image.title=castbot-runtime --label org.opencontainers.image.revision=${head} -t castbot-runtime:dev ${repo}" "$docker_log" || fail "local build args: $(cat "$docker_log")"
if grep -q 'buildx' "$docker_log" || grep -q -- '--push' "$docker_log"; then
  fail "local build used buildx or push"
fi

: >"$docker_log"
PATH="$stub:$PATH" \
  CASTBOT_DOCKER_LOG="$docker_log" \
  CASTBOT_RUNTIME_REPO="$repo" \
  bash "$script" build --platform linux/arm64 --tag castbot-runtime:arm64 --revision "$head"
grep -F -q "build --platform linux/arm64 --target runtime" "$docker_log" || fail "single-arch local platform: $(cat "$docker_log")"

set +e
PATH="$stub:$PATH" \
  CASTBOT_DOCKER_LOG="$docker_log" \
  CASTBOT_RUNTIME_REPO="$repo" \
  bash "$script" build --platform linux/amd64,linux/arm64 --tag castbot-runtime:multi >/tmp/castbot-runtime-image.out 2>/tmp/castbot-runtime-image.err
code=$?
set -e
[[ "$code" -eq 1 ]] || fail "multi-platform without push should fail"
grep -q 'multi-platform builds require --push' /tmp/castbot-runtime-image.err || fail "multi-platform error message"

rm -rf "$stub" "$repo"
rm -f "$tags" "$docker_log" /tmp/castbot-runtime-image.out /tmp/castbot-runtime-image.err
printf 'runtime image tests passed\n'
