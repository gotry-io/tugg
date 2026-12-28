# Commands on macOS

**Status: agreed, not built yet.** The decisions are [ADR 0009](../adr/0009-macos-commands-run-in-the-systems-sandbox.md) and [ADR 0008](../adr/0008-virtual-machines-for-what-containers-cannot-do.md).

## Which way for what

| A command that | Runs in |
|---|---|
| makes programs for macOS without Apple's tools, such as Go without cgo | A Linux container, as always |
| needs Xcode or Apple's SDK: building, unit tests, linters | The sandbox on the Mac |
| changes the system: needs `root`, sets routes, installs a service, tests an installer | A virtual machine with macOS |
| starts programs that use the sandbox themselves, such as the system's SSH server | A virtual machine with macOS |

The question is what a command does to the Mac, not what it makes. Compiling needs nothing that the sandbox lacks. A virtual machine is for commands that need a Mac of their own.

## What a project says

```toml
[environment]
system = "macos"
xcode = "27.2"

[[environment.install]]
run = "swift package resolve"
files = ["Package.swift", "Package.resolved"]
```

| Key | Meaning | Without it |
|---|---|---|
| `system` | `"linux"` or `"macos"` | `"linux"` |
| `xcode` | The version of Xcode, which has to be on the worker | Only the Command Line Tools |
| `image` | With `"macos"`: the virtual machine to run in | The sandbox on the Mac |

The other keys mean the same as in a container, but for `network`: on a Mac tugg cannot see whether a step used it. So a step has none unless `network = true`, and then it counts as having used it. Installing always has it.

A project has one environment, so a repository with an app and a server gets a `tugg.toml` in each of the two directories.

## What a worker needs

An account for tugg, made once by the owner. It is no administrator and not in the group `staff`, whose members can read much of the other home directories. It may log in over SSH with a key.

`tugg worker add` takes the account beside the Docker of the same Mac. It is one worker with one amount of memory, and what its owner gives holds for both together.

## A step in the sandbox

1. The step gets a directory with the project's files and a copy of its environment. Copies share their disk with the original until they write (APFS).
2. The runner starts the command in the sandbox, with an environment of its own: `HOME`, `TMPDIR` and the compilers' module cache are in the step's directory, and `DEVELOPER_DIR` names the Xcode.
3. It looks at the memory of the step's processes twice a second and ends the step above the limit. Time, disk and log have the same limits as [elsewhere](runner.md).
4. When the command has ended, the runner ends every process the account still has. Therefore **one step at a time** runs this way on a Mac.
5. Outputs, the record and the log are the same as in a container.

| The sandbox | Rule |
|---|---|
| Writing | The step's directory, `/dev`, and the account's own directories in `/var/folders` |
| Reading | All but home directories, other disks and tugg's own files |
| Network | None but the Mac itself, unless declared |

Three things learned while trying it:

- Several conditions in one rule mean "or". A rule that allows connections *from* the Mac itself allows all of them, so incoming and outgoing connections have a rule each.
- A server that a step starts on all addresses can be reached from the local network. The sandbox cannot prevent it, as Bazel notes in its source.
- SwiftPM uses the sandbox itself and needs `--disable-sandbox`.

The tests of the [boundary](engines.md) hold for this way too, where they apply.

## What is not known yet

- Whether simulators work. They run as services of the system, outside the sandbox.
- Whether everything works under an account that never logs in at the screen.

Signing with the owner's keys and real devices are left out.
