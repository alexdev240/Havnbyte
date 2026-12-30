# Change agents or computers

Git carries the code, decisions and test evidence. Local chats, unsaved edits, stashes, OAuth grants, private keys and runtime data do not travel with a clone.

## Leaving an active session

Ask the active agent to finish or checkpoint its current change and stop writing. It should update PROGRESS.md, inspect the staged diff, commit only project files and push to the active branch. A partial checkpoint stays on its work branch until checks pass. Confirm the remote branch points to the local commit. Keep a clean copy of any unsynced changes until verified.

## On another computer

Open the Havnbyte repository in Antigravity Desktop, Codex or Claude Code. A fresh clone works with the same files on Windows, Linux and macOS.

```sh
git clone https://github.com/alexdev240/Havnbyte.git
cd Havnbyte
git fetch origin
git branch -r --sort=-committerdate
```

For an existing checkout, inspect git status before switching and pull only with fast-forward when clean. If a newer work branch holds the checkpoint, inspect its PROGRESS.md and switch to that branch before continuing. Do not assume a newer dependency bot branch is the active project. Do not run two agents against the same checkout simultaneously.

**Paste this into any agent**

> Continue Havnbyte. Inspect Git and the most recent project handoff, read AGENTS.md, PROGRESS.md and MASTER_PROMPT.md, verify the last checkpoint and automatically implement the remaining roadmap. Keep main healthy and push checkpoints. Ask before changing agreed requirements.

Antigravity Desktop can use the project folder directly. Codex reads AGENTS.md. Claude Code imports it from CLAUDE.md. The same resume message works if automatic file discovery is disabled.

## Local setup

Pinned toolchain versions:
- **Go**: `1.27.5` (`CGO_ENABLED=0` for static builds; `CGO_ENABLED=1 go test -race` runs on Linux CI)
- **Node.js**: `26.x` (pinned in `.nvmrc`, `engines: >=22.0.0`, committed `web/package-lock.json`)
- **Single-command local verification**:
  - Linux/macOS: `./scripts/check.sh` or `make check`
  - Windows PowerShell: `powershell -ExecutionPolicy Bypass -File .\scripts\check.ps1` (uses `npm.cmd` safely)

Keep Linux-specific integration tests runnable on an isolated Linux host. Never copy a live gateway database or credentials to a developer machine for convenience. Authenticate each machine independently.
