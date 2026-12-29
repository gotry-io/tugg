# Engines

An engine runs attempts on a worker. tugg knows engines through the operations below and nothing else. There are three: Docker, the sandbox of macOS, and machines with macOS.

## Which one a step gets

The project says what it needs, and never names an engine. The coordinator looks for a worker that can give it and has room.

| A step needs | `tugg.toml` | It runs in | State |
|---|---|---|---|
| Linux, as nearly all do | Nothing | A container, with Docker | Built |
| Xcode or Apple's SDK | `system = "macos"` | [The sandbox of a Mac](macos.md) | Built |
| A Docker of its own | `containers = true` | A container in [a virtual machine](virtual-machines.md) on a Mac | Built |
| A macOS that it may change | `system = "macos"`, `changes-system = true` | [A virtual machine with macOS](macos-machines.md) | Built |

A worker is a machine, not an engine. A Mac can offer containers, the sandbox and both kinds of virtual machines, and all take from the one amount of memory that its owner gives. `tugg worker add` finds out [what a machine offers](macos.md#what-a-worker-offers), and `tugg status` shows it.

## Operations

| Operation | What it does |
|---|---|
| `Describe` | Processor architecture, processors and memory available to steps, an ID by which the same engine is recognized, and the images that are a part of the machine: on a Mac, its macOS and each Xcode |
| `Resolve` | Finds the exact image that a name stands for, such as the checksum of a tag, makes sure the worker has it, and says as which user its commands run. A login for the registry comes with the request and is not kept |
| `Import` | Makes an environment that holds one executable, the runner |
| `Talk` | Starts a short container and connects to its input and output, for sending and receiving files |
| `Begin` | Starts an attempt: environment, command, limits, network, volumes. It goes on without a connection. In a container the command starts as root, and the runner changes to the image's user. An attempt that starts containers gets all rights over the machine, and only an engine that knows that the machine is tugg's alone does that |
| `Follow` | The log from a given position, then that the attempt has ended |
| `OutOfMemory` | Whether the memory limit ended a process of an attempt, for kernels that do not tell the runner |
| `Measure` | The memory that an attempt uses at this moment, and the processor time it has used so far |
| `Limit` | Gives a running attempt another limit of memory |
| `Keep` | Makes an environment out of an ended attempt, without its volumes |
| `End` | Ends an attempt by force |
| `List` | What tugg has placed on this worker |
| `Weigh` | The same, with the space that each takes. It takes longer than `List`. An engine can leave volumes to the runner, which mounts them and adds up their files |
| `Remove` | Deletes one of these |

Copying files, time limits and judging how a command ended are not here. The [runner](runner.md) does them the same way with every engine.

An environment is made by running a command and keeping what it leaves. There is no operation for a Dockerfile. Running and keeping is what containers, virtual machines and sandboxes have in common, and installing gets the same limits, logs and recovery as every other step.

## What every engine has to hold

These are tests in `internal/engine/enginetest`. An engine that does not pass them all is not used. They run with the real runner. `make check` tests Docker, but for the shutdown and the power cut. `make inside` tests those, and all the others once more, with an engine inside a container: a new installation, which can store images in another way than the one on your machine, and which is tugg's alone (14). That is as close as it gets without pulling a plug: what the kernel had not yet written to the disk is not lost. The sandbox is tested where `TUGG_TEST_MAC` names [an account of tugg's](macos.md#what-a-worker-offers) on a Mac, such as `tugg@mac.example.com`, and the machines with macOS where [`TUGG_TEST_MACHINES`](macos-machines.md#in-the-terms-of-an-engine) names a prepared system.

1. An attempt that did not run to its end leaves no record of an ending, whether tugg ended it, the engine was shut down or the power failed.
2. A record that exists survives all of these.
3. `Begin` twice for one attempt gives one attempt. If somebody removed its container or its volume, beginning it once more does not run the command again: with the volume the runner sees that it has started, and in an empty volume it finds no step and records nothing.
4. An attempt goes on without a connection. Afterwards its log is complete, without gaps or repeats.
5. The runner starts in every image, also in one without a shell, and can read how often the memory limit ended a process.
6. Files arrive with their contents and executable bits, and are newer than everything in the environment.
7. The runner can see every packet that leaves the container, and none that stays inside. Where it cannot, as on a Mac, or where the command has all rights, a step that has the network counts as having used it. With the network turned off, nothing leaves.
8. The attempt sees no files of the machine, and not the engine's socket. The project's store is read-only for it.
9. What `Keep` makes contains all files the attempt left, and starting from it twice gives two separate copies.
10. `List` finds everything tugg has placed, and after `Remove` it is gone. It says so of an environment from which nothing can begin any more, such as an image whose name somebody took away. An environment can be removed before those that were made from it, and they still work.
11. The limit of memory can be changed while an attempt runs. A smaller one takes away files that the kernel keeps in memory, and swaps out what the attempt may swap; a larger one can be used at once. In a machine with macOS it cannot be changed. An attempt that exceeds the limit and its swap space is ended. Files that are not on the disk yet cannot be taken away, so `Measure` counts them, and nobody sets a limit below what it says.
12. A program finds the limit of memory where the system tells it, unless `Begin` says that it is hidden. Then it finds what the machine has. Everything else that the engine keeps from an attempt stays hidden as well.
13. A step finds nothing that another one has left, neither files nor processes, but for its caches. These are the same for each step of the project that comes later, also after one that was ended by force.
14. In a machine that is tugg's alone, a step can start containers, and it has all rights if it runs as root. The containers see its files, its ports and nothing of another step, count for its limit of memory, and end with it. The runner sees what they send.
15. `Weigh` counts what a step writes into a cache, and in an environment only what came to the one it was made from. So the sum is what is there, and what goes when all of it is removed.

## What does not cross the boundary

Names of containers and images, the engine's own codes and its error texts stay inside an engine. An error text can be shown to a person; no decision depends on it. Identities, records, the API and `tugg.toml` contain no engine.

## Docker

- The engine's socket is forwarded over SSH, which needs nothing but the socket. Where the SSH server forwards nothing, each connection is a `docker system dial-stdio` through the SSH connection that is there. So it is where only root may use the socket and the account may run `docker` with `sudo` without a password, as is usual on a NAS. Docker's own command uses this for `ssh://` addresses. `tugg worker add` tries both and keeps the one that works.
- An image is fetched by its checksum, so the tags the machine's owner uses stay as they are. tugg gives it a name of its own, also when somebody else has named it already, and removes the image with that name if nobody has another for it. So two installations of tugg can use one machine, and one that leaves takes nothing from the other.
- After a broken connection, the log is read again from a minute before its newest entry, and the entries seen are counted off (rule 4). The two outputs of a command are written down side by side, so the times in a log are not quite in order.
- `Keep` is a commit. It does not contain directories that the base image declares as volumes, such as the data directory of a database image.
- Docker can only say how much all volumes on a machine take, also those of others, and adds up every file for that. This took half a minute on a NAS. So the runner weighs those of tugg.
- An installation that stores images with containerd, as new ones do, has each layer twice, packed and unpacked. The sizes that Docker says, and so `Weigh`, count both.
- cgroup version 1, which older systems have, works too. Kernels before 4.13 do not count what the memory limit ended. There a step whose process was ended goes on until it ends by itself or reaches its time limit, and the runner says that it is not sure when a command seems to have succeeded, and Docker is asked, which notices it. If the container is gone by then, the step counts as interrupted. Docker supports version 1 until May 2029.
- A limit is hidden by masking the files that tell it, as Docker does with those that tell too much about the machine. A list of tugg's own takes the place of Docker's, so tugg asks a container that never starts what is in Docker's, and adds to it.
- Steps get a quarter of the usual claim on processors, so that the owner's containers come first.
- Where the machine has no swap space or does not count who uses it, as with cgroup version 1 on most systems, the limit is all a step has.

- A step with a Docker of its own runs in a privileged container that sees the machine's files read-only, for the programs of Docker. tugg does this only in [its own virtual machines](virtual-machines.md).

Docker passes all tests in version 29.10.2, and in version 24.0.2 on Linux 4.4 with cgroup version 1, December 2026. `TUGG_TEST_THROUGH` lets the tests run with the Docker of another machine, and `TUGG_TEST_WHOLE=1` says that this machine is tugg's alone.

## The sandbox of macOS

There is no engine on the Mac to talk to. The [runner](runner.md) for macOS does its part: the coordinator starts it over SSH for each operation, sends a line of JSON and gets one back. Everything else is in [macos.md](macos.md). [Machines with macOS](macos-machines.md) use the same operations, and tugg's part on the Mac does them.

## Other engines

From their documentation and source in December 2026. None of it has been tried.

| Engine | Fits | To be solved |
|---|---|---|
| Podman 6.2 | Offers Docker's API for create, start, wait, logs and commit | Whether it passes the tests |
| Apple `container` 1.8 | Create, logs, commit, limits, labels, volumes | Memory a task has freed is not returned to macOS |
| microsandbox 0.8 | Running without its client, memory limits, snapshots | Logs, and a store shared between sandboxes |
| Kubernetes | Running, limits, logs | No operation to keep a container as an image, so environments have to be made elsewhere |
