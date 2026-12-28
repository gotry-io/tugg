# Virtual machines

**Status: proposed, for when a project needs it. Nothing of this is built or tried.** The decision is [ADR 0008](../adr/0008-virtual-machines-for-what-containers-cannot-do.md). What is not known yet is under [the trial](#the-trial-comes-first).

Some steps need a Docker of their own, or a macOS that they may change ([which way for what](macos.md#which-way-for-what)). They get a virtual machine that is made for them and deleted afterwards.

## What a project says

A project says what it needs, not which engine gives it.

```toml
[environment]
image = "golang:1.27"
containers = true          # its commands start containers
```

```toml
[environment]
system = "macos"           # its commands change the system
image = "ghcr.io/cirruslabs/macos-golden-gate-vanilla:latest"
```

| Key | Meaning | Without it |
|---|---|---|
| `containers` | Whether commands can start containers. They find a Docker at the usual place, and it is empty each time | No |

With `system = "macos"`, `image` names the machine to run in. Without it, a command runs in [the sandbox of the Mac](macos.md). The other keys mean the same as in a container.

A task goes only to workers that can give this. If none can, tugg says what is missing and on which worker.

## What a worker needs

- A Mac with Apple silicon, and Tart 2.43 or newer.
- A user who is logged in. Since macOS 15, Apple's framework starts no machine while the user's keychain is locked.
- Space: a few GB for Linux with Docker, about 35 GB for macOS (sizes of the public images, December 2026).

`tugg worker add` finds Tart as it finds Docker. A worker can have both. **What its owner gives to tugg holds for both together,** because they share one memory.

## Steps on macOS

| | In a container | In a machine with macOS |
|---|---|---|
| Base | An image, by its checksum | The same, in the format of Tart |
| Environment | `Keep` is a commit | The stopped machine is kept, and copied for each step |
| Starting | Less than a second | Copy and boot |
| Runner | For Linux | One for macOS, which does the same |
| Files | A store and a volume | A disk for each: the store read-only, the attempt's own |
| Memory limit | The kernel ends a process | The machine has no more. macOS moves memory to its disk first, so a step gets slow before it fails |
| Network | [Watched](runner.md#watching-the-network) | Not known, so it counts as used |
| At most | 16 at a time | 2 at a time, by Apple's license and kernel |

- **Caches** are a disk for each project. A disk belongs to one running machine, so a second step at the same time gets a copy, and only the first one's changes are kept.
- **Memory** is taken from start to end. Nothing is learned from earlier runs: a step gets 8 GB, or what `memory` says.
- **What is left out:** real devices, signing with the owner's keys, and Macs with an Intel processor.

## Steps that start containers

The machine runs Linux with Docker, and tugg uses that Docker as if it were one more worker. So the environment, the runner, the log and the records are the ones there are. The only difference is that the step's container gets this Docker's socket and the machine's network.

- The machine is a copy of one that has the project's environment already. What the step's own containers download is gone afterwards, unless it is in the environment.
- It takes memory from start to end, 4 GB if the project does not say more.
- Whether the step used the network is watched as always. Fetching an image counts.

## The engine

Tart gets an engine of its own behind the [boundary](engines.md), and has to pass the same tests, on both systems. It is driven by its command over SSH.

- Everything tugg places is in a directory of Tart that belongs to this installation. It is separate from the owner's machines, and removing the worker deletes it.
- A machine has to go on when the SSH connection ends, and be found again.
- The log is written inside the attempt's disk by the runner, since Tart keeps none. `Follow` reads it from a position.

## The trial comes first

Each of these can change the design. They are tried by hand on one Mac before anything is built.

| Question | Good enough |
|---|---|
| Does a machine start over SSH, with the screen locked, and go on without the connection? | Yes, both |
| How long is it from copying to the first command? | 30 seconds, or 5 with a machine that was put to sleep |
| How much longer do real tests take than directly on the Mac, with full caches? | A third |
| Does a record survive when the machine is cut off right after it was written? | Always |
| Does the Mac stay usable with a machine of 8 GB beside the containers? | No swapping |
| Do tugg's own tests pass in a Linux machine? | All of them |

## Order

1. The trial
2. Steps that start containers, because nearly everything for them exists, when a project needs them
3. Steps that change macOS, when a project needs them
