# The project file and the commands

## tugg.toml

```toml
[environment]
image = "python:3.13"
caches = [".mypy_cache"]
shared-caches = ["/root/.cache/uv"]

[[environment.install]]
run = "pip install uv==0.9.2"

[[environment.install]]
run = "uv sync --frozen"
files = ["pyproject.toml", "uv.lock"]

[command."make check"]
memory = "6GB"
```

Without `image`, tugg [recognizes the environment](recognition.md) from the project's files, and a project that needs nothing else has no `tugg.toml` at all. `tugg init` writes one with what it recognizes.

The file above is enough for `tugg make check`: the command runs as one step that reads every file of the project. The project's files are those Git tracks, and new ones it does not ignore, as they are on disk, also in its submodules.

`on = ["arm64"]` at the top, before `[environment]`, says which [labels](assignment.md#labels) a worker needs for the project's commands.

[Caches](steps.md#caches) are what makes the next run fast:

| Key | Directories | Belongs to |
|---|---|---|
| `caches` | Below the project's directory, like `.mypy_cache`, or a full path in the container (on macOS, one in the home directory, like `~/Library/Caches/x`) | The project. All worktrees of its repository have the same ones |
| `shared-caches` | A full path in the container, or one in the home directory | Every project that names the same path |

**Commands that start containers,** such as `docker compose up` or tests with a database in a container, say `containers = true` under `[environment]`. So do commands that need all rights over a Linux, for example to set up networks. Each gets [a virtual machine with a Docker of its own](virtual-machines.md), which takes a worker that is a Mac with Apple silicon.

**Commands that need macOS** run on a Mac instead of in a container. `system = "macos"` says so, and has [two keys of its own](macos.md#what-a-project-says). Those that change the system, for example because they need `root` or install a service, say `changes-system = true` as well, and each gets [a virtual machine with macOS](macos-machines.md#what-a-project-says).

**Planned:** a command can be described as steps, so that they run side by side and on several machines, and one whose files are unchanged keeps its result. The command you type stays the same:

```toml
[command."make check".step.lint]
run = "make lint"
inputs = ["Makefile", "pyproject.toml", "src/**"]

[command."make check".step.test]
run = "make test"
inputs = ["Makefile", "pyproject.toml", "src/**", "tests/**"]
memory = "4GB"
```

| Key | Meaning | Without it |
|---|---|---|
| `run` | The command, given to `sh -c` | |
| `inputs` | The files the step sees | All files of the project |
| `outputs` | Files to bring back into the project after a success | None |
| `needs` | Steps that come first; their outputs are visible | None |
| `memory` | What it has for itself from its beginning to its end; more is a failure | What earlier runs used, and 1 GB for the first. It may use more as long as [nobody else needs it](assignment.md#memory-is-lent) |
| `cpus` | The most processors it gets | What is free, as far as it can use them |
| `timeout` | The longest it may run | 1 hour |
| `network` | Whether it may use the network | Yes, and tugg watches whether it does. On macOS: no. With `containers = true` or `changes-system = true`: yes, and it counts as having used it |
| `repeatable` | Whether an interrupted step may be run again by itself although it used the network | No |
| `on` | The labels a worker needs, instead of those at the top | Those at the top |
| `in` | The [environment](#several-environments) that the command always has | The one under `[environment]` |
| `git` | Whether the files are put in a new Git index first, for commands such as `git diff` or `git ls-files` | Yes, if the image has Git |

Most projects need none of the limits: [every step has them anyway](assignment.md#limits-of-one-step).

A command runs in the directory in which you typed it. An unknown key is an error. So is a pattern in `inputs` that matches nothing.

**Outputs** come back into a project in which you may have gone on working. A file that was changed since you gave the command stays as it is, unless it is the same. tugg names it and ends with 125, because whoever goes on with these files would not have the ones of the task; `tugg fetch` has them. Files that are brought back get the time at which their command was given. So of two commands with the same outputs, the one given last counts, whichever ends last, and make sees that a source was changed meanwhile. A file that a tool has written with an old time, as `cp -p` does, is not noticed.

**The network.** Nothing has to be set. A step that did not use the network is repeated by itself after an interruption. One that did is not, and tugg says what it asked for ([why](../adr/0006-the-network-is-watched.md)). `network = false` makes sure that a step does not use it. Installing an environment may use the network, since dependencies come from there.

### A file of your own

A project that has no `tugg.toml` and is not to get one, for example because it belongs to others, can have one that only you see:

```bash
tugg init --local     # writes .git/tugg.toml
```

- It is in the Git directory, so Git neither tracks nor shows it, and it goes when you delete the clone. All worktrees of the repository have the same one.
- It has the same keys, and belongs to the top directory of the repository.
- If the project has a `tugg.toml` there as well, yours counts and nothing of the other one. tugg says so with each command.
- `tugg init --local` writes a copy of the project's `tugg.toml` if there is one, and otherwise what tugg [recognizes](recognition.md).

Git keeps its own personal settings in the same place, such as `.git/info/exclude`. mise has `mise.local.toml` beside the shared file, which has to be hidden from Git and copied to each worktree. (Documentation of December 2026.)

### Several environments

A project whose checks have to pass on Linux and on macOS needs both, often for the same command:

```toml
[environment]              # for each command that does not say otherwise
image = "rust:1.99.1"

[environments.mac]
system = "macos"
xcode = "27.2"

[command."make app"]
in = "mac"
```

- `tugg --in mac cargo test` runs a command in the environment with this name. `in` says it for a command that always belongs there.
- Each has all keys of `[environment]`, and takes none from it, so everything about it is in one place. If it names no image, tugg [recognizes](recognition.md) one, as always.
- The same command in two environments is two commands to tugg: each has its own `caches`, and what is known of its earlier runs. Both can run at once. `shared-caches` are the same for all, since they belong to no project.
- What `[command."..."]` says of a command holds in each environment.
- A name consists of small letters, digits and hyphens. A name that the file does not have is an error, and tugg lists those that it has. `tugg status` shows the name after the command.

[pixi](https://pixi.prefix.dev/latest/tutorials/multi_environment/) has the same, read in December 2026: `[environments]`, the option `--environment`, and an environment that a task has by itself.

## Commands

| Command | What it does |
|---|---|
| `tugg <command>` | Runs a command of the project |
| `tugg run -- <command>` | The same, for a command that has the name of one below |
| `tugg init` | Writes a `tugg.toml` with the environment that tugg [recognizes](recognition.md); with `--local`, [one that only you see](#a-file-of-your-own) |
| `tugg status` | The workers, the steps on them and what they use, the tasks, what waits and why |
| `tugg log <task>` | The log, followed while the task runs |
| `tugg fetch <task> <directory>` | Brings its outputs into a new directory |
| `tugg cancel <task>` | Ends a task |
| `tugg worker add <address>` | [Adds a machine](#adding-a-worker), or looks at it anew |
| `tugg worker list` | The workers, and the steps on them |
| `tugg worker remove <name>` | Removes everything of tugg from it |
| `tugg upgrade` | [Gets the latest version](release.md#installing) and starts the coordinator with it |
| `tugg setup` | Puts the coordinator on this machine. The install script does this. Given again, it writes the service anew and starts it |
| `tugg uninstall` | Removes everything of tugg: from all workers, then here |
| `tugg coordinator` | Runs the coordinator in a terminal, without placing a service |

- `--on <label>` before a command takes only workers with this label, name or architecture. Several are separated by commas.
- `--in <name>` before a command takes [another environment](#several-environments) of the project.
- `--refresh-image` before a command looks up again what the image's tag stands for.
- `--json` and `--watch`, with `status` and `worker list`, print the same as data, and go on showing it.
- Ctrl-C stops watching and says how to look again. The task goes on.

tugg ends with the command's exit code. It ends with 125 when tugg itself could not finish the task, as `docker run` does, so a script can tell a failed check from a check that did not happen. A command that ended with 0 and failed all the same, for example because a part of it ran out of memory, gives 1.

### Adding a worker

`tugg worker add laptop.example.com` is the whole setup, on the machine of the coordinator. It connects, finds the engine, runs a small calculation and shows what tugg may use there. The machine has to have two things, and the command says which one is missing:

- an SSH server that accepts your key (on a Mac: Remote Login in the system settings), whose key your `ssh` knows already;
- a running container engine that your account may use, or may use through `sudo` without a password. A Mac with Apple silicon can do without one, if it only runs [steps on macOS](macos.md#what-a-worker-offers), in the sandbox or in machines.

| Address | Example |
|---|---|
| This computer | `local` |
| A name from the settings of `ssh`, with its user, port, key and jump hosts | `laptop` |
| A host name or an IP address | `nas.example.com`, `192.0.2.7`, `2001:db8::7` |
| With a user or a port | `me@192.0.2.7`, `192.0.2.7:2222`, `ssh://me@[2001:db8::7]:2222` |

What the settings of `ssh` say about a name, such as a port or a key, holds for that name and not for the machine's IP address. Whichever address is used, `ssh <address>` has to work without a question; if it does not, tugg says so.

| Option | Meaning | Without it |
|---|---|---|
| `--name nas` | What the worker is called | The host in the address |
| `--macos` | Four steps can run on macOS at once, on a Mac; `--macos 2` makes it two. Each has [an account of its own](macos.md#what-a-worker-offers), which tugg makes there with your consent | None. A worker keeps those that it has |
| `--macos-machine` | Steps can change macOS there, on a Mac, each in [a virtual machine](macos-machines.md#what-a-mac-needs). tugg prepares the newest macOS for that, with your consent | A worker keeps what it has |
| `--yes` | You agree to what would be prepared for that, so tugg does not ask | It asks |

The coordinator connects again by itself after each interruption, so it cannot answer questions. When ssh asks for a password, or whether an unknown machine is the right one, `tugg worker add` offers to run `ssh-copy-id` in your terminal, which puts your public key there. You answer ssh itself, and tugg does not see the password. If you have no key, `ssh-keygen` makes one first. Without a terminal, tugg only says what is wrong. The same machine cannot be added twice under two names.

**The same command looks at a worker anew,** for example when it has Docker or more memory by now. It says what has changed, and keeps the environments and caches there. While a step runs there, it has to wait.

`tugg worker remove` needs the machine to answer, since it deletes there what tugg has placed. For one that will never answer again there is `--lost`: nothing is deleted there, and its steps count as interrupted. If it comes back all the same, adding it deletes what was left.

`tugg uninstall` shows what it will remove and asks. Tasks that have not ended are canceled. If a worker does not answer, nothing on this computer is deleted, so that nothing is forgotten.

A worker that does not answer is not replaced by the computer you work on. The task waits, and tugg says since when the worker has not answered.

### What tugg may use

tugg takes [most of a machine](assignment.md#side-by-side-on-one-machine), and other programs come first. To give it less or more, write that into `~/.tugg/config.toml` on the computer of the coordinator:

```toml
[worker.nas]
memory = "6GB"
cpus = 3
disk = "60GB"
labels = ["home"]

[worker."mac.example.com"]   # a name with dots needs the quotes
memory = "12GB"
```

| Key | Meaning | Without it |
|---|---|---|
| `memory` | What all steps there can have together, 256 MB at least | Three quarters of what there is |
| `cpus` | How many processors all steps there can have together | All but one |
| `disk` | How much tugg may [keep](keeping.md) there | A fifth of the disk, at most 100 GB |
| `labels` | [Labels](assignment.md#labels) that a command can ask for | None |

`disk` under `[coordinator]` is the same for the computer of the coordinator itself, and 10 GB without it.

- **The next command goes by it.** Nothing has to be started again or added again. What waits already goes by it a moment later.
- **What runs goes on.** A step keeps the memory that it has declared or uses, and its processors. [What it was lent](assignment.md#memory-is-lent) beyond that goes back, and the next step waits until there is room.
- **Without the line,** it is the usual again.
- **A mistake is said, not guessed at.** While the file cannot be read, has an unknown key, or gives more than the machine has, each new command ends with 125 and says what is wrong. `tugg status` says it too. What was said last holds for all that runs or waits. A part for a name that is no worker does no harm, so it can be written before the worker is added; `tugg status` mentions it.

What a command needs is in the project's `tugg.toml`, and what a machine gives is here, because all projects share the machine ([ADR 0010](../adr/0010-the-owner-writes-the-limits-into-a-file.md)).
