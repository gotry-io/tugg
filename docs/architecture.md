# Architecture

What tugg is for is in the [vision](vision.md). This document covers stage 1 of the [roadmap](roadmap.md): tests and builds. Details are in [design/](design/README.md).

## Parts

| Part | Where it runs | What it does |
|---|---|---|
| Command line | The computer you work on | Reads the project, sends a task, shows its log, ends with its exit code |
| Coordinator | The same computer. One on a machine that stays on is [planned](roadmap.md) | Keeps the queue, the record of every attempt, the results and the files. It runs no tasks itself unless its machine is also a worker |
| Worker | A machine with room | Runs steps in containers, [on macOS](design/macos.md), or in virtual machines when they [start containers themselves](design/virtual-machines.md) or [change macOS](design/macos-machines.md). It has a container engine and an SSH server, and [nothing of tugg is installed](adr/0004-nothing-installed-on-workers.md) |
| Runner | Inside the containers on a worker, or under an account of its own on a Mac | Receives files, starts a step's command and writes down [how it ended](design/runner.md). The coordinator brings it along |

You install one executable, which contains all of it. The worker can be the same computer, too.

```
you ── tugg make check ──▶ coordinator ── SSH ──▶ container engine on the worker
                           queue, records,         one container per attempt
                           results, files
```

## A task from start to end

1. The command line reads `tugg.toml` and lists the project's files with their checksums. The coordinator names the ones it does not have, and gets those.
2. The coordinator [chooses a worker](design/assignment.md), or waits until one has room.
3. It computes the [identity](design/steps.md#identity) of each step, under which every attempt is recorded.
4. The worker gets the files it does not have. The environment is made if it does not exist yet.
5. The step runs in a container of its own, with the files it declares. The runner places them, starts the command, enforces the time limit and watches whether the network is used. If the connection breaks, the container goes on, and the log is picked up where it stopped.
6. The runner records how the command ended. The coordinator fetches that record and the output files, stores them, then records the result, then removes the container.
7. The command line prints the result and ends with the command's exit code. If you closed it in between, `tugg log` shows the same.

## What can be replaced

tugg uses Docker, the sandbox of macOS for what needs a Mac, and Apple's virtual machines for what changes one. It depends on each in one place. The [engine boundary](design/engines.md) says what tugg needs from whatever runs a step. It is written from tugg's needs, not from Docker's API, and comes with tests that every engine has to pass.

| What outlives a change of engine | Why |
|---|---|
| Commands and `tugg.toml` | They name images in the standard OCI format, and no engine |
| Results, logs and output files | The coordinator keeps them, and identities do not contain the engine |
| How a step is started and how it ended | The runner does this, the same way in every engine |
| Environments, caches and the files on a worker | They are made or sent again; losing them costs time only |

## Packages

| Package | Contents | May use |
|---|---|---|
| `cmd/tugg` | The command line. It puts the parts together | `api`, `client`, `config`, `coordinator`, `engine`, `engine/docker`, `engine/mac`, `engine/mac/site`, `ledger`, `load`, `login`, `payload`, `project`, `runner`, `ssh`, `virtual` |
| `internal/project` | `tugg.toml`, the project's files, and the environment they ask for | `engine`, `pattern`, `runner` |
| `internal/config` | What the owner says about the machines: `config.toml` | `project` |
| `internal/client` | Talks to the coordinator | `api`, `runner` |
| `internal/api` | The requests and answers | `load`, `runner` |
| `internal/coordinator` | Choosing a worker, queue, attempts, recovery | `api`, `config`, `step`, `ledger`, `load`, `store`, `engine`, `runner`, `virtual` |
| `internal/load` | How busy a machine is, and how full its disk | |
| `internal/step` | Identities | `runner` |
| `internal/ledger` | Records, in SQLite | `api`, `engine`, `runner` |
| `internal/store` | Files by checksum | |
| `internal/ssh` | Reaches other machines with the system's `ssh` | |
| `internal/login` | Finds the user's logins for registries | `engine` |
| `internal/payload` | Carries what tugg brings to workers: the runner for each system and architecture, and the program that starts virtual machines | |
| `cmd/tugg-runner` | The program inside containers, on a Mac, and in a virtual machine | `engine/mac/sandbox`, `engine/mac/site`, `runner`, `virtual/guest` |
| `cmd/tugg-virtual` | The program on a Mac that starts virtual machines | `engine/mac/machine`, `engine/mac/site`, `virtual/mac` |
| `internal/runner` | Receiving, running, sending, and what is exchanged about steps, files and endings | `macos`, `pattern` |
| `internal/macos` | Does for an account on a Mac, or for a whole one, what the kernel does for a container: its processes, what they use, its files | |
| `internal/pattern` | Patterns for the paths of a project | |
| `internal/engine` | The boundary: its operations and types | |
| `internal/engine/docker` | The Docker engine | `engine` |
| `internal/engine/mac` | The engines for macOS, on the side of the coordinator | `engine`, `engine/mac/site` |
| `internal/engine/mac/site` | What they have in common on the Mac: the operations and the files | `engine`, `macos`, `runner` |
| `internal/engine/mac/sandbox` | Steps in the sandbox, under accounts of tugg's | `engine`, `engine/mac/site`, `macos`, `runner` |
| `internal/engine/mac/machine` | Steps in machines of their own | `engine`, `engine/mac/site`, `macos`, `runner`, `virtual/network`, `vz` |
| `internal/engine/enginetest` | The tests every engine passes | `engine`, `runner` |
| `internal/engine/enginetest/probe` | What those tests run as a step | |
| `internal/virtual` | Reaches what starts virtual machines on a Mac, on the side of the coordinator | `runner` |
| `internal/virtual/mac` | The same, on the Mac: machines with Linux and their disks | `macos`, `runner`, `virtual/network`, `virtual/relay` |
| `internal/virtual/network` | The network of a virtual machine, whatever runs in it | |
| `internal/vz` | Speaks to Apple's framework for virtual machines: installs macOS, starts machines with it, and makes disks for them | |
| `internal/virtual/guest` | The same, in the machine | `runner`, `virtual/relay` |
| `internal/virtual/relay` | What the Mac and the machine say to each other | |
| `internal/lint` | Tests that compare the source with these documents | |

A test checks this table. Only `internal/engine/docker` imports Docker's packages, only `cmd/tugg` chooses an engine, and what runs inside containers uses nothing outside the standard library. Only what runs on a Mac uses `golang.org/x/sys`, and only `internal/vz` uses `purego`.

## Technology

| Layer | Choice |
|---|---|
| Language | Go, without cgo ([why](adr/0002-go-and-one-executable.md)) |
| Containers | The Docker Engine API, through `github.com/moby/moby/client` ([why](adr/0003-an-engine-boundary-of-our-own.md)) |
| Reaching a worker | The system's `ssh`: one connection, which leads to the engine and reads how busy the machine is |
| On a Mac without containers | The system's `sandbox-exec` and an account of its own ([why](adr/0009-macos-commands-run-in-the-systems-sandbox.md)). `golang.org/x/sys` (BSD), which SQLite's module brings along anyway, for what macOS tells of processes |
| Virtual machines | [vfkit](https://github.com/crc-org/vfkit), fetched on the Mac that needs it, and the network of `github.com/containers/gvisor-tap-vsock` (Apache-2.0) in the program that starts it ([why](adr/0008-virtual-machines-for-what-containers-cannot-do.md)) |
| Virtual machines with macOS | Apple's framework, through `github.com/ebitengine/purego` (Apache-2.0), and `golang.org/x/crypto/ssh` to reach them ([why](adr/0011-steps-that-change-macos-get-a-mac-of-their-own.md)) |
| Inside containers | The runner, a static executable from the same source, contained in tugg's ([why](adr/0005-a-program-inside-the-container.md)) |
| Records | SQLite, through `modernc.org/sqlite` |
| API | HTTP and JSON on a Unix socket |
| Project file, and the owner's file | TOML, through `github.com/BurntSushi/toml` |
| Whether a person is at the terminal | `github.com/mattn/go-isatty` (MIT), which SQLite's module brings along anyway. The standard library cannot tell a terminal from `/dev/null` |

A dependency beyond this table needs a reason, a permissive license compatible with Apache-2.0 (MIT, BSD, ISC, Apache-2.0 or MPL-2.0), and a line here.

## What tugg places on a machine

This is the only list.

| Machine | What | Removed by |
|---|---|---|
| Coordinator | The directory `~/.tugg` ([your settings](design/project-file.md#what-tugg-may-use), records, files, socket); one service of the user, a launch agent on macOS or a systemd user unit on Linux; while it runs, a directory for sockets among the temporary files | `tugg uninstall` |
| Worker | Containers, images and volumes in the container engine, all labeled `tugg` | `tugg worker remove`, or `tugg uninstall` for all workers |
| A Mac that runs steps on itself | The accounts `tugg`, `tugg2` and so on with their home directories, and a group `tugg`, which `--macos` makes with your consent | Their contents by `tugg worker remove`; the accounts by their owner, as tugg says then |
| A Mac that starts virtual machines | The directory `~/.tugg/<installation>` in the account that tugg uses, with [a program, vfkit and the disks](design/virtual-machines.md#what-tugg-places-on-the-mac) | `tugg worker remove`, or `tugg uninstall` for all workers |
| A Mac that starts machines with macOS | The directory `~/.tugg/<installation>-macos` in the account that tugg uses, with a program, [macOS](design/macos-machines.md#what-a-mac-needs) and the disks of environments and caches, which `--macos-machine` makes with your consent | `tugg worker remove`, or `tugg uninstall` for all workers |
| The computer you work on | The executable, at `~/.local/bin/tugg` if the install script placed it | `tugg uninstall`, or deleting it |

`tugg setup` shows what it will place before it does.

## Security

- The coordinator listens on a Unix socket that only its user can open, and on no network.
- Whoever may use Docker on a Linux machine controls that machine, as its administrator does. tugg uses an account you name, and gives a step neither the engine's socket nor files of the machine.
- tugg has no accounts or keys of its own. It reaches workers with your `ssh`, and keeps no password or key.
- On a Mac without containers, a step has the kernel in common with the owner, is held by [an account and a sandbox](design/macos.md), and cannot read the home directories of others.
- A step that starts containers or changes macOS has all rights over a virtual machine that holds nothing of the owner. One [with macOS](design/macos-machines.md#a-step-in-its-machine) can read the compilers of the Mac.
- A container keeps tasks apart; it is not meant for hostile code. tugg runs the code of its user.
