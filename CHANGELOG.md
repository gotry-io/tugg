# Changelog

User-visible changes by version. Versions follow [Semantic Versioning](https://semver.org). Before 1.0, each version can change the command line, `tugg.toml` and the API, and says so here.

## [Unreleased]

## [0.4.4] - 2026-12-29

- What tugg keeps has a size limit: images, environments, caches, the files of projects and the disks of virtual machines take a fifth of a machine's disk at most, and never more than 100 GB. `disk = "60GB"` under `[worker.<name>]` in `~/.tugg/config.toml` says something else. A tenth of the disk stays free, or 20 GB on a large one, even if tugg then keeps nothing. What was unused for longest goes first, nothing that a step uses goes, and what no step has used for 30 days always does. The coordinator keeps 10 GB of files, outputs, logs and records, which `disk` under `[coordinator]` changes. `tugg status` shows how much is kept. **The first task after the upgrade can delete much,** if there is more than that: everything can be made again, but logs and outputs of old tasks are gone then.
- Projects in Swift need no `tugg.toml`: `tugg swift test` runs on a Mac, with the Xcode that `.xcode-version` names or the newest one there, and with the packages that `Package.resolved` names. `/usr/bin/sandbox-exec` may run outside tugg's sandbox then, because SwiftPM opens one itself.
- A `tugg.toml` that only you have: `tugg init --local` writes it to `.git/tugg.toml`, for a project that is not to have one, for example because it belongs to others. All worktrees of the clone use it.
- `xcode = "newest"` takes the newest Xcode that a Mac has.
- The programs in `outside-sandbox` may run outside the sandbox while an environment is made, too. Before, `swift package resolve` under `install` failed.
- While a machine has not answered yet, tugg names it once. Before, it could repeat the name of a Mac more than ten times.
- In a machine with macOS that is prepared from now on, an account that a command makes has a temporary directory of its own, as on every Mac.
- When a command needs an Xcode in a machine with macOS for the first time, tugg says that it starts this Xcode. Before, it spoke of an image that it fetches, and of a registry if that failed.

## [0.4.3] - 2026-12-29

- Commands that change macOS: they need `root`, set routes, load services or try an installer. With `changes-system = true` beside `system = "macos"`, each gets a virtual machine with macOS that is new each time, where `sudo` asks for no password. `tugg worker add <address> --macos-machine` prepares a Mac with Apple silicon and macOS 27 for it. This fetches 26 GB from Apple and then takes about 10 minutes, and nobody has to be there. Two can run at once on a Mac, since Apple allows no more. System Integrity Protection is off in such a machine, unless the project says `sip = true`. `tugg status` shows `macOS VMs` for a worker that can do this.
- A project can have more than one environment, for example Linux and macOS: `[environments.mac]` in `tugg.toml` describes another one with the same keys as `[environment]`, and `tugg --in mac <command>` runs a command there. `in = "mac"` under `[command."..."]` says it for a command that always belongs there.

## [0.4.2] - 2026-12-29

- Commands with `containers = true` have all rights over their virtual machine, also when they start no containers: tests that set up networks, `ping` in a network namespace, `tcpdump`, and WireGuard with raw packets work. They always count as having used the network, so an interrupted one runs again by itself only if `tugg.toml` says `repeatable = true`.
- With `containers = true`, one process can open 524,288 files instead of 4,096.

## [0.4.1] - 2026-12-29

- After the coordinator had started again, for example with `tugg upgrade`, tasks could wait for each other without end if an environment had to be made at that moment. Canceling one of them helped. This was so since 0.3.0.
- How much of a machine tugg may use, and its labels, are in a file now: `~/.tugg/config.toml`, with `memory`, `cpus` and `labels` under `[worker.<name>]`. The next command goes by a change; nothing has to be added or started again, and what runs goes on. `--memory`, `--cpus` and `--label` of `tugg worker add` are gone. **After the upgrade,** write your labels into the file, since those of an older version do not count any more, and your limits too: they hold for now, but `tugg worker add` would work them out anew.
- `tugg worker add` for a Mac that is a worker already keeps its accounts for macOS, also without `--macos`, and says what has changed.

## [0.4.0] - 2026-12-28

- Commands that start containers themselves, such as `docker compose up` or tests with a database in a container. `containers = true` under `[environment]` in `tugg.toml` asks for it. Each such command gets a Docker of its own, which is empty and sees the project's files and ports as on your own computer. It runs in a small virtual machine that tugg starts for it on a Mac with Apple silicon and ends afterwards; nothing has to be installed there. `tugg status` shows `VMs` for a worker that can do this.
- When a command on macOS was interrupted and ran again, another one could take its account in between, so that both ran under it. The account now stays with the command.
- `tugg worker add --macos` says in a few lines what it is about to do on the Mac. It shows the script only when asked, and what the programs of macOS write only when something went wrong.

## [0.3.1] - 2026-12-28

- Programs that choose their size by the memory they find at their start, such as Node.js and Java, find that of the machine, unless `memory` in `tugg.toml` says what the command has. Before, they found what tugg lent to the command at that moment, so a type check could end with "JavaScript heap out of memory" although there was enough.

## [0.3.0] - 2026-12-28

- Commands that need macOS, such as those that use Xcode. `system = "macos"` in `tugg.toml` asks for it, and `xcode = "27.2"` for a version of Xcode. They run on a Mac with Apple silicon, in the sandbox of macOS and under an account that cannot read your files. `tugg worker add <address> --macos` makes such accounts, after showing how. Such a Mac needs no Docker.
- More commands run at once, and each can use more. A command that never ran has 1 GB of memory set aside instead of 2, and may use all that no other command needs. When another one comes, what is not used goes to it. A command that needs more than there is gets slower first, since a part of it is swapped out.
- A command that runs out of memory all the same is not run again by itself any more. tugg says so and ends with 125. With `memory` in `tugg.toml`, a command has that much for itself from its beginning to its end; one that needs more has failed.
- Processors are set aside by what a command used on average, not at its busiest.
- `tugg status` and `tugg worker list` say what each machine runs: containers, macOS with which versions of Xcode, or both. A task goes only to machines that have what it needs.
- The files of Git submodules are sent too. Before, a command did not find them.
- A command that runs out of memory is ended at once. It used to go on for as long as its other processes had work, although it could not succeed any more.
- When tugg does not repeat a command because it had used the network, it names what the command had looked up.

## [0.2.1] - 2026-12-28

- Commands that run for the first time no longer have a machine to themselves: 2 GB of memory are set aside for each, so several run side by side. One that needs more runs again with all the memory the machine offers. If it had used the network, it ends with 125 instead, and has that memory the next time; `memory` in `tugg.toml` gives it more from the beginning.
- A command that has run out of memory on a small machine goes to a larger one the next time.

## [0.2.0] - 2026-12-28

- A project needs no `tugg.toml` any more. tugg sees from its files which versions of Go, Node.js, Python and Rust it needs, installs what its lock files name, and says what it takes. `tugg init` writes that into a `tugg.toml`, to be changed.
- Images from private registries: tugg uses the logins that `docker login` and `podman login` have left on the coordinator's computer.
- A worker whose SSH server does not forward connections works, if it has the `docker` command.
- When a machine asks for a password, or is not known yet, `tugg worker add` offers to put your public key there with `ssh-copy-id`.
- `tugg upgrade` brings the latest version and starts the coordinator with it. The speed of each worker is measured again by itself.
- A task goes to a machine by what its command takes and by how fast and how idle the machines are at that moment. One slow run no longer speaks against a machine.
- When other programs have taken the memory of a machine while an environment was made there, the task looks for another place instead of starting.
- `tugg setup` and `tugg uninstall` fail when nobody is there to answer their question, instead of ending as if all was done. `--yes` agrees beforehand.

## [0.1.1] - 2026-12-27

The first version. It runs a command of your project in a container, on one of your machines.

- `tugg <command>` sends the project's files as they are on disk, runs the command in the environment that `tugg.toml` describes, shows its log and brings its outputs back. It ends with the command's exit code.
- The environment is a base image and the commands that install the rest. It is made once on each machine, and again when one of the files it is made from changes.
- `tugg worker add` takes this computer or any machine that `ssh` reaches, by name or IP address, with a Docker that your account may use, also through `sudo`. Nothing is installed there.
- A task goes to the machine on which it is done first, as far as earlier runs tell. Machines have labels, and `--on` or `on` in `tugg.toml` asks for them. Without room anywhere, a task waits and says for what.
- `caches` keep what tools remember, such as `.mypy_cache`, for the next run of the project, and `shared-caches` keep downloads for all projects.
- `tugg status` shows the machines, what runs on them, what it uses and what waits, once, continuously or as JSON.
- A task goes on when the connection breaks, when the coordinator stops and while this computer is closed, and its result is fetched afterwards. What may have ended either way is reported as interrupted, never as a success.
- `tugg uninstall` removes everything of tugg from all machines.
