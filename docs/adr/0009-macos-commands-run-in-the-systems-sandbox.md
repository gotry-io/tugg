# 0009: macOS commands run in the system's sandbox

Status: accepted

## Context

Building and testing Apple software needs macOS and Xcode, and there are no macOS containers. [ADR 0001](0001-tasks-run-in-linux-containers.md) named a virtual machine per task as the way. The public image with Xcode is 77 GB to download and 94 GB on disk (December 2026), and a machine holds its memory from start to end. That is too much for a laptop that somebody works on, and on which the same Xcode is installed already.

## Decision

A step that needs macOS runs directly on a Mac the user owns, with two things around it:

- **an account of its own,** which is no administrator and cannot read the home directories of others;
- **the system's sandbox** (`sandbox-exec`), which allows writing only to the step's own directories, and no network unless the project asks for it.

tugg watches the memory of the step's processes and ends the step above its limit.

What the sandbox cannot give is done in a virtual machine: [ADR 0008](0008-virtual-machines-for-what-containers-cannot-do.md).

## Rationale

- Nothing is downloaded, and commands run at full speed with the Xcode that is there.
- The tasks are the user's own code. The sandbox has to stop mistakes, not attackers.
- Bazel (9.4) runs its actions on macOS this way, and Nix can.
- It was tried with all tests of a real app, under an account of its own: 1,531 of 1,560 passed. The other 29 start the system's SSH server, which uses the sandbox itself, and a sandbox cannot be opened inside another. With that server outside, 28 of them passed as well. The last one expects that nobody answers at a certain address, and the network there answers for every address.
- The account makes the sandbox's rules simple. Apple's compilers write to temporary directories that belong to the account, whatever `TMPDIR` says.

## Alternatives

- **A virtual machine for every step on macOS:** stronger, for the price above. The Command Line Tools alone, which are small, cannot build an app: tools such as `xcstringstool` come only with Xcode.
- **The sandbox under the owner's account:** nothing to set up. The step would share temporary directories and running services with the owner.
- **The account without the sandbox:** a step could use the network unnoticed, and write wherever everybody may.

## Consequences

- Hard rule 4 has an exception for macOS.
- The result depends on the versions of macOS and Xcode. They are part of a step's identity.
- The memory limit is enforced by looking, so a step can exceed it for a moment.
- A project can name programs that run outside the sandbox. They are still held by the account, and the step counts as having used the network. For a project in Swift that has no `tugg.toml`, tugg names `/usr/bin/sandbox-exec` itself, because SwiftPM needs it.
- The kernel is shared with the owner. This is not for code that nobody trusts.
- Apple calls `sandbox-exec` deprecated, without a date or a successor for this use. If it disappears, virtual machines remain.
- Making the accounts needs the password of an administrator once. A helper with these rights on the Mac could make and delete them for each step. It would need the password once as well, and would be there all the time.
- An account runs one step at a time.
