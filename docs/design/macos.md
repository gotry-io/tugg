# Commands on macOS

**Status: agreed, not built yet.** The decisions are [ADR 0009](../adr/0009-macos-commands-run-in-the-systems-sandbox.md) and [ADR 0008](../adr/0008-virtual-machines-for-what-containers-cannot-do.md).

## Which way for what

| A command that | Runs in |
|---|---|
| makes programs for macOS without Apple's tools, such as Go without cgo | A Linux container, as always |
| needs Xcode or Apple's SDK: building, unit tests, linters | The sandbox on the Mac |
| changes the system: needs `root`, sets routes, installs a service, tests an installer | A virtual machine with macOS |
| starts a program that uses the sandbox itself, such as the system's SSH server | The sandbox, with [that program outside](#programs-outside-the-sandbox) |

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
| `outside-sandbox` | Programs that run without the sandbox, by their full paths | None |
| `image` | With `"macos"`: the virtual machine to run in | The sandbox on the Mac |

The other keys mean the same as in a container, but for `network`: on a Mac tugg cannot see whether a step used it. So a step has none unless `network = true`, and then it counts as having used it. Installing always has it.

A project has one environment, so a repository with an app and a server gets a `tugg.toml` in each of the two directories.

## What a worker needs

One or more accounts for tugg. `tugg worker add mac.example.com --macos 1` makes them, and asks for the password of an administrator at that moment. It is not kept, and nothing later needs these rights. An account is no administrator and not in the group `staff`, whose members can read much of the other home directories. tugg logs in with the owner's SSH key.

**An account runs one step at a time.** So the number of accounts is the number of steps that can run this way at once, and further ones wait. Two steps under one account would share a home directory, and the processes that one leaves behind could not be told from those of the other. An account that has nothing to do takes about 20 MB of disk.

Accounts are made beforehand and not for each step, because that would need the rights of an administrator all the time. Each step still finds a clean one: its processes have been ended and its home emptied. Nix does the same with its build users.

The accounts belong to the worker that has the Docker of the same Mac. It is one worker with one amount of memory, and what its owner gives holds for both together.

Removing the worker empties the accounts and leaves deleting them to the owner, since macOS can refuse that over SSH.

## A step in the sandbox

1. The step gets a directory with the project's files and a copy of its environment. Copies share their disk with the original until they write (APFS).
2. The runner empties the account's home directory and starts the command in the sandbox. `HOME` is that directory, because a program that logs in, or asks the system, gets the same answer. `TMPDIR` and the compilers' module cache are in the step's directory, and `DEVELOPER_DIR` names the Xcode.
3. It looks at the memory of the step's processes twice a second and ends the step above the limit. Time, disk and log have the same limits as [elsewhere](runner.md).
4. When the command has ended, the runner ends every process of the account but tugg's own. A process that has left its parent, as servers do, is found in no other way.
5. Outputs, the record and the log are the same as in a container.

| The sandbox | Rule |
|---|---|
| Writing | The step's directory, the account's home, its directories in `/var/folders`, and `/dev` |
| Reading | All but the home directories of others and other disks |
| Neither | The account's SSH keys, and what tugg keeps there of other steps |
| Network | None but the Mac itself, unless declared. Names of other machines are not looked up either |
| Signals | Only to processes of the step |

Because a home directory is emptied and processes are ended, tugg refuses to work under an account that is an administrator, or whose name does not begin with `tugg`.

Learned while trying it:

- Several conditions in one rule mean "or". A rule that allows connections *from* the Mac itself allows all of them, so incoming and outgoing connections have a rule each.
- The system looks up names for a program that has no network. The program asks it through a socket on the Mac, and that one has to be closed too. `localhost` needs no such question.
- A server that a step starts on all addresses can be reached from the local network. The sandbox cannot prevent it, as Bazel notes in its source.
- SwiftPM uses the sandbox itself and needs `--disable-sandbox`.

Emptying the home leaves a few empty directories, such as `Library/Preferences`, which macOS protects from being deleted.

## Programs outside the sandbox

A program in the sandbox cannot open one of its own. The system's SSH server does that for each connection, before anybody has logged in, and hangs up if it cannot. No rule helps, however much it allows. So a project can name programs that start without the sandbox:

```toml
[environment]
system = "macos"
outside-sandbox = ["/usr/sbin/sshd"]
```

What such a program starts is outside as well. A command given to that SSH server can use the network and write everywhere the account may. The account still cannot read the owner's files. A step with such a program counts as having used the network.

Bazel does this for `/bin/ps`, for all actions. Here nothing is outside unless the project says so.

The tests of the [boundary](engines.md) hold for this way too, where they apply.

## What replaces a container

Tried in December 2026 with a small Go program under such an account, on macOS 27. It needs no C compiler and no rights of an administrator.

| A container has | On a Mac |
|---|---|
| A memory limit | The kernel tells the memory of each process, as Activity Monitor shows it. The runner adds them up |
| An end for all its processes | The list of the account's processes |
| Running on without a connection | A session of its own, and a locked file that shows whether the runner lives |
| A copy of its environment | One call copies a directory with all in it: 10,000 files in 0.16 seconds |

An environment is what installing has left in the home directory and in the step's directory. The versions of macOS and Xcode take the place of the image.

## What is not known yet

- Whether simulators work. They run as services of the system, outside the sandbox.
- Whether everything works under an account that never logs in at the screen.

Signing with the owner's keys and real devices are left out.
