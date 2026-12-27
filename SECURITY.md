# Security policy

tugg is young, and security fixes go into the latest release.

Please do not report security issues in public issues. Use "Report a vulnerability" on this repository's Security tab (GitHub private vulnerability reporting). Replies and follow-up happen there.

Please include, where possible: the version or commit, the systems and the container engine involved, how to reproduce the problem, and its impact.

What tugg protects and what it does not is described in [docs/architecture.md](docs/architecture.md#security). A container keeps tasks apart and is not meant for hostile code: tugg runs the code of its user. Of particular interest are a step that reaches files, processes or the engine of the machine it runs on, another user who reaches the coordinator, a task that is reported as a success and was none, and secrets that appear in a log or a record.
