# Auto tool-approval tests

Classification, authorization, and host-judge checks for the Auto level. The Connections page already offers Auto. This slice adds cases and records what ran on this machine. No screenshots.

## Covered

- Shell rules: read-only commands, local format and test, local git, deletes, privilege changes, piped remote scripts, and production-shaped deploys (`helm upgrade`, `doctl` delete, `fly deploy`, `vercel --prod`, `gh workflow run`).
- Connection rules: catalog reads, drafts and comments, thread replies, public DNS, mail, Stripe writes, and DigitalOcean `invoke_tool` names that list, create, or delete.
- Another account's stored level or model key does not approve this account's call. The evaluator reads only this account's policy and key.
- With bash set to Auto, `ls` is approved with `via` `auto` and the card stays off the page. `rm -rf` stays pending. A raw HTTP write stays a card. Always allow, Deny, and Ask keep their existing behavior.
- An ambiguous command may call the owner's model. A high reply leaves the card and writes `approval.auto`. A reply that is not usable, a missing key, and a command the rules already mark high do not approve. The judge has no tools.

A shell `git push` is high when the command text contains a default-branch marker, including a space followed by `main`. A push whose arguments include a file named `main.go` can therefore stay a card.

## Commands

`gofmt` on the dirty Go files. `go vet` on `internal/risk`, `internal/web`, `internal/store`, `internal/connect`, and `internal/castcfg` (no findings).

```
go test -race -count=1 ./internal/risk/ ./internal/web/ -run 'TestDecide|TestJudge|TestAutoJudge|TestAutoDoesNotJudge|TestAutoApproves|TestAutoLeaves|TestAutoForwards|TestAutoIgnores|TestAutoLevel|TestNamedToolPolicy|TestNoDashes' -timeout 15m
```

Result on 2026-12-06: `internal/risk` ok (1.241s), `internal/web` ok (45.531s).

```
go test -race -count=1 ./internal/web/ -run 'TestModelProxy|TestAnthropicForwarder' -timeout 10m
```

Result: `internal/web` ok (21.569s).

The judge tests publish the fake provider URL under the same lock the hook reads. They wait until `autoPermission` returns before reading the hit count. The card is stored before that call returns, so an earlier read could observe zero hits.

## Full module race

`go test -race ./...` on this machine exited 1. That run was before the hook-wait fix. `TestAutoJudgeHighLeavesTheCard` and `TestAutoJudgeFailClosed` failed in it because they read the hit count while the hook was still in flight. Both pass in the focused race run above.

The same full run also failed outside this change:

- `internal/bundle` and `internal/castlet` ownership tests: "ownership test must not run as root".
- `internal/castlet` `TestModelKeyStaysOffTheRuntime`: key env empty. `TestReloadAppliesARotatedSecret` and `TestCommandOptInIsOnlyAName`: permission denied creating files under `/tmp`. `TestDeadRuntimeIsNotReady`: runtime pid was not written.
- `internal/guestwrap` `TestDesktopMCPUsesTheLocalSession`: "This machine is too small for a computer. A computer needs a large machine, 8 vCPU and 16 GiB."
- `internal/tooliso`: environ still readable, helper exit 126 "command refused", and "this test must not run as root".
- `internal/web` `TestImageRootBoundary`: the package timed out after 10 minutes while that test was building the runtime image.

This note does not claim `go test -race ./...` passed.
