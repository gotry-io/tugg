# What is kept

tugg keeps what makes the next run fast, and the results of earlier ones. All of it can be made again or done without, so tugg deletes it by itself, and its owner never has to. The decision is [ADR 0012](../adr/0012-what-tugg-keeps-has-one-limit.md).

| Where | What |
|---|---|
| On a worker | Images that tugg had fetched, [environments, caches](steps.md#environment), the files of projects, and the disks of [virtual machines](virtual-machines.md#what-tugg-places-on-the-mac) |
| On the coordinator's computer | The files of projects and the outputs of tasks, logs, and records |

## How much

1. **All of it on a machine has one limit,** whichever way its steps run: a fifth of the disk, at most 100 GB. `disk = "60GB"` in [`~/.tugg/config.toml`](project-file.md#what-tugg-may-use) says something else.
2. **A disk that is nearly full comes first.** With less than a tenth of it free, or less than 20 GB on a large one, tugg gives up what it keeps until there is that much, or until it keeps nothing. It does not matter who has filled the disk.
3. **What no step has used for 30 days goes from a worker,** however much room there is.
4. **On the coordinator's computer** the limit is 10 GB, and `disk` under `[coordinator]` changes it. This is counted apart, also if that computer is a worker.

macOS as `--macos-machine` has prepared it is not counted and stays, because its owner has asked for it. The same holds for tugg's own programs and the disk from which its machines with Linux start, about 0.5 GB. `tugg worker remove` deletes all of them.

## What goes first

What was unused for longest, whatever it is. A step uses its image, its environment, its caches and the files of its project, all at the same moment. An environment goes before the one it was made from, since deleting that one alone would free nothing.

What a step uses stays, also when the limit is exceeded. What a later step finds missing is made again. This costs time and changes no result.

A virtual machine with Linux has a disk of its own with all of this inside. It is treated like any worker while it runs. One that does not run can only be deleted as a whole, and goes when its last step was the longest ago.

On the coordinator's computer, a task goes with everything that belongs to it: its record, its log and its outputs. The ones that ended first go first. A task that has not ended stays with its files, and so does everything that was used within the last two hours. Outputs can go shortly before their task. `tugg log` and `tugg fetch` say when what they are asked for was deleted. What tugg knows of a command from its earlier runs goes with the last of them.

## When

- **While a step runs there,** once an hour at most, beside the step. Only then is the disk of a virtual machine within reach.
- **Before a step** if the disk is nearly full, every ten minutes at most. The step waits for it, since otherwise it could fail for lack of space that tugg itself takes, but for a minute at most: a full disk is often a slow one. Its log says so.
- **After a step** if there was too much and the step had used it, every ten minutes at most, too.
- **On the coordinator's computer** when the coordinator starts and after a task, once an hour at most.

## How it is counted

Each thing without what it shares with the one it was made from. An image of 900 MB with an environment of 950 made from it are 950 together. The same holds for copies on a Mac, which share their disk until they write: `du` shows 27 GB for an environment of which 0.5 are its own.

An image counts as nothing if somebody else on that machine has a name for it, because it would stay.

What a step needs while it is still being made is not found on the machine yet. It stays in the records nevertheless.

`tugg status` shows for each machine how much was kept when it was last looked at, and how much may be. More than that is there only while steps need it.

**On a Mac, what was deleted can take its space for another day,** if Time Machine makes snapshots there, which still have it. So for a disk that is nearly full, what tugg has deleted there during the last 24 hours counts as free. Otherwise it would delete more and more, and nothing would change.

## Comparable tools

Read in December 2026, from documentation and source.

| Tool | Keeps |
|---|---|
| BuildKit | At most 60 % of the disk or 100 GB, whichever is less; leaves 20 GB free, but may always have 10 GB. The longest unused first, and downloads and caches of commands earlier than the rest |
| Kubernetes | Everything, until the disk is 85 % full; then deletes images until it is 80 %, the longest unused first |
| Nix | Everything; can be told to delete when less than `min-free` is left, until `max-free` is |
| Bazel, for its cache on the disk | Everything; can be told a size and an age, and deletes when it has had nothing to do for 5 minutes |
| ccache | 5 GB, the longest unused first |
| Go 1.27 | What was used in the last 5 days, whatever its size |
| Cargo | Downloads for 3 months, and what it can make again without the network for one |
| HTCondor 24 | The 8 Docker images used last |

tugg takes the limit and the space that stays free from BuildKit.
