# PR 200 approval stack in chat

When the chat shows several settled approval cards in a row, it renders one accordion labeled **3 approvals**. Expanding it shows the same folded per-tool cards as before. Agent status lines between those decisions are folded into the stack. A user message still breaks the run: one lone approved card stays on its own. Pending cards, secret cards, and a single decision stay unchanged (covered by existing S07b shots).

`groupFoldedApprovals` runs after `weaveCards` on agent page load and in stopped-turn HTML. Unit tests live in `pages_group_test.go`. Browser checks use `TestShotsApprovalStack`.

Headless Chrome, dark and light, 1280 and 390, no sideways scroll. Demo data only. Atlas, three approved tools, then one more solo approval.

## Screenshots

- `stack-collapsed-dark-1280.png`, `stack-collapsed-dark-390.png` collapsed stack in chat
- `stack-collapsed-light-1280.png`, `stack-collapsed-light-390.png` collapsed stack in chat
- `stack-open-dark-1280.png`, `stack-open-dark-390.png` expanded stack with folded cards inside
- `stack-open-light-1280.png`, `stack-open-light-390.png` expanded stack with folded cards inside

Pending, secret, and single-decision behavior: existing S07b evidence (`docs/evidence/S07b/`), unchanged by this change.

## Tests

- `go test -race ./internal/web/ -run 'TestGroupFolded|TestApprovalStack|TestDecidedApproval'`
- `go test -tags shots -race ./internal/web/ -run TestShotsApprovalStack`
- `go test -race ./internal/web/... -timeout 40m` (CI-sized web package run)