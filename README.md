# tugg

> Several small tugboats move a ship that none of them could move alone. tugg does that with your computers: you hand it a task, and the machines you own do it together.

```bash
tugg make check   # the command you already use, on a machine that has room for it
```

- **Your commands stay as they are.** Put one word in front. There are no build files to rewrite.
- **The same everywhere.** A task runs in a container made from your project's image, tools and lock files, so it does not depend on what a machine happens to have installed.
- **The next run is faster.** It finds the environment, the downloads and what the tools remember of the last one, also from another worktree.
- **All your machines, one queue.** A task goes to the one that is done first. Without room anywhere it waits, and says for what.
- **Interruptions are normal.** A laptop closes, a connection drops, a machine restarts. What was finished stays finished.
- **Never a false success.** A result that is not certain is reported as such.

Status: **new**. Its authors use it for their own projects, and the command line and `tugg.toml` can still change ([roadmap](docs/roadmap.md)).

## Install

On macOS or Linux, on the computer you work on:

```bash
curl -fsSL https://tugg.gotry.io/install.sh | sh
```

The script checks the download, puts one program into `~/.local/bin`, and runs `tugg setup`, which shows what it will place and asks first. `tugg upgrade` brings the latest version. `tugg uninstall` removes everything, from all machines.

## Use

**1. Name a machine.** It needs Docker and an SSH server. If that asks for a password, tugg offers to have your key put there. Nothing else is placed on the machine itself.

```bash
tugg worker add laptop             # a name from the settings of ssh, or a host name
tugg worker add me@192.0.2.7:2222  # an IP address
tugg worker add local              # this computer
```

**2. Put `tugg` in front of a command,** in a Git repository:

```bash
tugg make check
```

tugg sees from the project's files which versions of Go, Node.js, Python, Rust and Xcode it needs, and installs the packages of its lock files. It says what it takes, and keeps it for the next run.

tugg sends the files as they are on your disk, committed or not, runs the command on the machine that is done first, and shows its log. It ends with the command's exit code, so scripts and AI agents use it like the command itself. It ends with 125 when it could not find out how the command ends.

**3. If a project needs something else,** say so in a `tugg.toml` in its top directory. `tugg init` writes one with what tugg has found, to begin with, and `tugg init --local` one that only you have. The image can be any that Docker can fetch, also from a registry for which `docker login` has a login:

```toml
[environment]
image = "python:3.13"
caches = [".mypy_cache"]                  # what tools remember, for the next run
shared-caches = ["/root/.cache/uv"]       # downloads, for all projects

[[environment.install]]
run = "pip install uv"

[[environment.install]]
run = "uv sync --frozen"
files = ["pyproject.toml", "uv.lock"]     # made again when one of these changes
```

**4. If a command needs a Mac,** such as one that uses Xcode, it runs on the Mac itself, in the sandbox of macOS and under an account that cannot read your files:

```bash
tugg worker add laptop --macos   # makes accounts for that, once you agree
```

```toml
[environment]
system = "macos"
xcode = "27.2"
```

A project in Swift alone needs no `tugg.toml` for that. One that needs Linux too has [both](docs/design/project-file.md#several-environments): `[environments.mac]` instead of `[environment]`, and `tugg --in mac make test`.

[Commands on macOS](docs/design/macos.md) says what such a command finds there, and what it does not.

If it also changes the system, because it needs `root`, sets routes or installs a service, `changes-system = true` gives it [a Mac of its own](docs/design/macos-machines.md): a virtual machine with macOS that is new each time. `tugg worker add laptop --macos-machine` prepares that, with 26 GB from Apple.

**5. If a command starts containers itself,** such as `docker compose up`, it gets a Docker of its own, which is empty each time and sees the project's files. This takes a worker that is a Mac with Apple silicon, where tugg starts [a small virtual machine](docs/design/virtual-machines.md) for the command. Nothing has to be installed for that:

```toml
[environment]
containers = true
```

**6. If tugg takes too much of a machine,** or could take more, say so in `~/.tugg/config.toml`. The next command goes by it. Without that, tugg takes three quarters of the memory and all processors but one:

```toml
[worker.laptop]
memory = "6GB"
cpus = 4
labels = ["fast"]   # for commands that ask for it with --on fast
```

**Further commands:**

```bash
tugg status --watch      # the machines, what runs on them, what waits and why
tugg --on arm64 make     # only on machines with this name, label or architecture
tugg log 12              # a task's log, also long after it ended
tugg help
```

[The project file and the commands](docs/design/project-file.md) has all of it.

## What it does not do

It runs commands in Linux containers and on Macs with Apple silicon, so nothing that needs Windows. It serves one person, not a team. One command runs on one machine; splitting it over several is [the next stage](docs/roadmap.md).

## Documentation

- [Vision](docs/vision.md): for whom it is, what it promises, comparable products
- [Architecture](docs/architecture.md): the parts, what is placed on a machine, security
- [Design](docs/design/README.md): choosing a machine, caches, recovery, limits
- [Contributing](CONTRIBUTING.md) and [reporting a security issue](SECURITY.md)

A [GoTry](https://gotry.io) project, licensed under [Apache-2.0](LICENSE).
