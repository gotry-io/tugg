# Architecture decision records

One record per decision with a lasting effect on the design: context, decision, rationale, alternatives, consequences.

**Amendment rule:** until version 1.0 a record is revised in place and describes the current decision; earlier versions are in Git. From 1.0 on, an accepted record stays as it is, and a new one supersedes it.

| No. | Decision | Status |
|---|---|---|
| [0001](0001-tasks-run-in-linux-containers.md) | Tasks run in Linux containers | Accepted |
| [0002](0002-go-and-one-executable.md) | Go, SQLite, one executable | Accepted |
| [0003](0003-an-engine-boundary-of-our-own.md) | Docker, behind a boundary of our own | Accepted |
| [0004](0004-nothing-installed-on-workers.md) | Nothing of tugg is installed on workers | Accepted |
| [0005](0005-a-program-inside-the-container.md) | A small program of ours inside the container | Accepted |
| [0006](0006-the-network-is-watched.md) | The network is available, and its use is watched | Accepted |
| [0007](0007-environments-from-the-projects-files.md) | Environments from the project's files, on images of others | Accepted |
| [0008](0008-virtual-machines-for-what-containers-cannot-do.md) | Virtual machines for what containers cannot do | Accepted |
| [0009](0009-macos-commands-run-in-the-systems-sandbox.md) | macOS commands run in the system's sandbox | Accepted |
| [0010](0010-the-owner-writes-the-limits-into-a-file.md) | The owner writes the limits of a machine into a file | Accepted |
| [0011](0011-steps-that-change-macos-get-a-mac-of-their-own.md) | Steps that change macOS get a Mac of their own | Accepted |
| [0012](0012-what-tugg-keeps-has-one-limit.md) | What tugg keeps has one limit for each machine | Accepted |
