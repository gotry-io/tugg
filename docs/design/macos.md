# Commands on macOS

In the sandbox of a Mac. Commands that change the system get [a machine with macOS](macos-machines.md) instead. The decision is [ADR 0009](../adr/0009-macos-commands-run-in-the-systems-sandbox.md).

## Which way for what

| A command that | Runs in |
|---|---|
| makes programs for macOS without Apple's tools, such as Go without cgo | A Linux container, as always |
| starts containers itself, such as `docker compose`, or needs all rights over a Linux | [A virtual machine with Linux](virtual-machines.md) |
| needs Xcode or Apple's SDK: building, unit tests, linters | The sandbox on the Mac |
| changes the system: needs `root`, sets routes, installs a service, tests an installer | [A virtual machine with macOS](macos-machines.md) |
| starts a program that uses the sandbox itself, such as the system's SSH server | The sandbox, with [that program outside](#programs-outside-the-sandbox) |

The question is what a command does to the Mac, not what it makes. Compiling needs nothing that the sandbox lacks. A virtual machine is for commands that need a Mac of their own.

## What a project says

```toml
[environment]
system = "macos"
xcode = "27.2"
caches = [".build", "~/Library/Developer/Xcode/DerivedData"]

[[environment.install]]
run = "swift package resolve"
files = ["Package.swift", "Package.resolved"]
```

| Key | Meaning | Without it |
|---|---|---|
| `system` | `"linux"` or `"macos"` | `"linux"` |
| `xcode` | The version of Xcode, as the program itself says it, or `"newest"` for the newest one there. It has to be in `/Applications` of the worker | The Command Line Tools, or the newest Xcode on a Mac that has only that |
| `outside-sandbox` | [Programs that run without the sandbox](#programs-outside-the-sandbox), by their full paths | None |

With `system = "macos"` there is no `image`. The other keys mean the same as in a container, with two differences:

- **`network`:** on a Mac tugg cannot see whether a step used it. So a step has none unless `network = true`, and then it counts as having used it. Installing always has it.
- **Caches** outside the project are in the home directory: `~/Library/Caches/org.swift.swiftpm`.

tugg [recognizes](recognition.md#the-image) the environment of a project in Swift.

A project that needs Linux as well has [two environments](project-file.md#several-environments).

## What a worker offers

```bash
tugg worker add mac.example.com --macos
```

A Mac with Apple silicon can run containers, steps on itself, and steps in [machines with macOS](macos-machines.md#what-a-mac-needs), or only some of these. One with containers runs [commands that start some](virtual-machines.md) too. tugg looks when it adds the worker, and writes down what is there.

| Known of a worker | From | Looked at again |
|---|---|---|
| Whether it runs containers | A Docker that answers | When it is added again |
| Whether virtual machines can start | The Mac itself | When it is added again |
| How many steps run on macOS at once | The accounts made with `--macos` | When it is added again |
| The macOS for machines | What `--macos-machine` has prepared | When it is added again |
| The version of macOS, of the Command Line Tools and of each Xcode | The Mac itself | With each new connection, since its owner updates them |

`tugg status` and `tugg worker list` show it, and a task goes only to workers that have what it needs. If none has, it ends at once and says what is missing. A Mac with neither the Command Line Tools nor an Xcode has no compiler and no Git, so it is not accepted.

**Accounts.** Steps on macOS run under accounts that are only for them, called `tugg`, `tugg2` and so on. There are four, so four steps can run at once if the memory is enough; `--macos 2` makes two. Those that are missing are made at that moment: tugg says in a few lines what it is about to do, and shows the script to whoever wants to read it. Then `sudo` asks for the password of an administrator, which tugg does not see. Nothing later needs these rights. An account is no administrator, is not shown at the login window, and is not in the group `staff`, whose members can read much of the other home directories. Only the owner's SSH key opens it. Its shell is `/bin/sh`: tugg reaches the account over SSH, outside the sandbox, and zsh would run what a step has written to `~/.zshenv` each time.

**An account runs one step at a time,** and further ones wait. Two steps under one account would share a home directory, and the processes that one leaves behind could not be told from those of the other. An account that has nothing to do takes about 20 MB of disk.

Accounts are made beforehand and not for each step, because that would need the rights of an administrator all the time. Each step still finds a clean one. Nix does the same with its build users.

**The accounts, the Docker and the virtual machines of a Mac are one worker** with [one amount of memory](assignment.md#side-by-side-on-one-machine). What its owner gives holds for all of them together, so a step on macOS waits for a container that needs the memory, and the other way round.

Removing the worker deletes what tugg has placed under the accounts. The accounts themselves stay, since macOS can refuse to delete them over SSH. tugg says how the owner deletes them.

## A step in the sandbox

1. The step gets a copy of its environment. Copies share their disk with the original until they write (APFS).
2. Everything of the last step is gone before the command starts: the processes of the account are ended, its shared memory (System V) is deleted, its home directory and its directory for temporary files are emptied. Only `.ssh` and `.tugg` stay, and no step can read them. A step can protect its files from being deleted, and that is taken away.
3. The project's files are placed in `~/work`, and the command starts there, in the sandbox. `HOME` is the home directory of the account, because a program that asks the system gets the same answer. `TMPDIR` is the one that macOS gives to the account, since Apple's compilers use it whatever the variable says. `DEVELOPER_DIR` names the Xcode, and `PATH` has only what comes with macOS.
4. Twice a second the runner looks at the memory of the step's processes, and ends the step above the limit. The limit is in a file that the coordinator can [change meanwhile](assignment.md#memory-is-lent). macOS itself decides what it compresses or swaps, so the runner adds up what is allowed for both. Time, disk and log have the same limits as [elsewhere](runner.md#limits).
5. When the command has ended, the runner ends every process of the account but tugg's own, and those that belong to macOS itself, such as the one that keeps preferences. A process that has left its parent, as servers do, is found in no other way.
6. Outputs, the record and the log are the same as in a container. A pattern for outputs that leads through a link to `.ssh` or `.tugg` is refused.

If the process that sees to a step is ended by force, the runner ends as well and writes no record. What it leaves is cleaned up before the next step.

| The sandbox | Rule |
|---|---|
| Writing | The account's home, its directories in `/var/folders`, and `/dev`. The rights of the home directory itself stay as they are, since the SSH server would let nobody in otherwise |
| Reading | All but the home directories of others, other disks, and `/opt` and `/usr/local`, where package managers put things |
| Neither | The account's SSH keys, and what tugg keeps there of other steps |
| Network | None but the Mac itself, unless declared. Names of other machines are not looked up either |
| Signals | Only to processes of the step |

**Tools from Homebrew are not there,** although the Mac may have them. They differ from Mac to Mac, and a result would depend on something that nobody declared. A project installs what it needs with `install`, into the home directory or its own.

Because a home directory is emptied and processes are ended, tugg refuses to work under any account that it has not made: one that is an administrator, is not called `tugg` or `tugg` and a number, or whose first group is not `tugg`.

Learned while building it:

- Several conditions in one rule mean "or". A rule that allows connections *from* the Mac itself allows all of them, so incoming and outgoing connections have a rule each.
- The system looks up names for a program that has no network. The program asks it through a socket on the Mac, and that one has to be closed too. `localhost` needs no such question.
- A server that a step starts on all addresses can be reached from the local network. The sandbox cannot prevent it, as Bazel notes in its source.
- SwiftPM uses the sandbox itself. It needs `--disable-sandbox`, or `/usr/bin/sandbox-exec` [outside](#programs-outside-the-sandbox).
- When a service of macOS is ended, it takes about 10 seconds until macOS starts it again, and programs wait for that. So these stay.

Two things stay from step to step: a few empty directories, such as `Library/Preferences`, which macOS protects from being deleted, and shared memory with a name (`shm_open`) that a step does not remove. macOS does not list the latter. It is gone when the Mac starts again.

## Programs outside the sandbox

A program in the sandbox cannot open one of its own. The system's SSH server does that for each connection, before anybody has logged in, and hangs up if it cannot. No rule helps, however much it allows. So a project can name programs that start without the sandbox:

```toml
[environment]
system = "macos"
outside-sandbox = ["/usr/sbin/sshd"]
```

This holds for the commands that install something, too. What such a program starts is outside as well. A command given to that SSH server can use the network and write everywhere the account may. The account still cannot read the owner's files. A step with such a program counts as having used the network.

Bazel does this for `/bin/ps`, for all actions. Here nothing is outside unless the project says so, but for one program that a [recognized project in Swift](recognition.md#the-image) needs: `/usr/bin/sandbox-exec`, with which SwiftPM opens its own sandbox. What runs through it is confined by SwiftPM's rules and by the rights of the account.

## What replaces a container

| A container has | On a Mac |
|---|---|
| A memory limit | The kernel tells the memory of each process, as Activity Monitor shows it. The runner adds them up |
| An end for all its processes | The list of the account's processes |
| Running on without a connection | A session of its own, and a locked file that shows whether the runner lives |
| A copy of its environment | One call copies a directory with all in it: 10,000 files in 0.16 seconds |
| An image, by its checksum | The build numbers of macOS and of the Xcode. After an update, environments are made again |
| A container engine | [The runner](runner.md), which the coordinator brings along. It is started over SSH for each operation, under the account, and needs no rights of an administrator |
| A quarter of the usual claim on processors | A lower priority (`nice`) |

Under an account, tugg has one directory, `~/.tugg`, which holds for each installation of tugg the runner, the environments, the volumes and the attempts. Two installations can use one account. Their steps take turns.

**Caches** are moved to their places when a step begins, and back when it has ended. So nothing is copied, and tools find them where they expect them. If the Mac loses its power in between, the next step puts them back first. A cache that cannot be moved back is lost, and the log says so. It does not keep the account from the next step.

**After a power cut** a file can be there without all of its contents. So an environment gets its name when it is on the disk, and the checksum of the runner is compared with each new connection.

It passes the [tests of every engine](engines.md#what-every-engine-has-to-hold), a shutdown and a power cut among them, on macOS 27.3 in December 2026. The two were imitated by ending everything under the account at once. An empty step takes 0.3 seconds.

## What is not known yet

- Whether simulators and tests of a user interface work. Simulators run as services of the system, outside the sandbox.
- Whether everything works under an account that never logs in at the screen.

Signing with the owner's keys and real devices are left out.
