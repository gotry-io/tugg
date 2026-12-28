# Virtual machines

**Status: proposed. The way below was [tried by hand](#what-was-tried) in December 2026, and nothing of it is built.** The decision is [ADR 0008](../adr/0008-virtual-machines-for-what-containers-cannot-do.md).

Some steps start containers themselves: tests with a database in a container, `docker compose`, the tests of tugg. The Docker that such a step uses must not be the one of the machine's owner. So it gets one of its own, inside a virtual machine on the worker.

## What a project says

A project says what it needs, not which engine gives it.

```toml
[environment]
containers = true          # its commands start containers
```

- **Docker is at the usual place,** `/var/run/docker.sock`, and it is empty each time. The commands `docker` and `docker compose` are there too, unless the image has its own.
- **It sees the step's files.** `docker run -v $PWD:/data` works, and so does a port on `localhost`, as on one's own computer.
- **All other keys mean what they always mean.** Installing, caches, limits, logs and records are the same.

A task goes only to workers that can give this. If none can, it ends at once, and tugg says what is missing.

## What a worker needs

A Mac with Apple silicon that runs containers already. There is nothing to install and nothing to say: `tugg worker add` finds out, and `tugg status` shows it. No administrator is asked, and nobody has to be logged in at the screen.

## Machines on demand

A machine runs Linux with a Docker, and tugg uses that Docker as if it were one more worker. So the environments, the files, the caches, the runner and the records are the ones there are.

A step with `containers = true` runs there in a container that has all rights, but only over that machine. Before the command, the [runner](runner.md) starts a second Docker inside this container:

| | Follows from it |
|---|---|
| Its data are in a volume of the attempt | It is empty each time, and is deleted with the attempt |
| It sees the files of the step's container | Paths mean the same for the command and for its containers |
| It uses the network of the step's container | The runner [watches](runner.md#watching-the-network) what its containers send, too. Fetching an image counts as using the network |
| It is under the memory limit of the step's container | The limit holds for the step and its containers together |
| It is a process of the step's container | It ends with the step, however that ends |

The time until this Docker answers does not count as time of the command. If it does not answer within 30 seconds, the step could not be run.

**One for each step that runs.** A step takes a machine that is there and has nothing to do, one with its environment first. If there is none, tugg makes another one. There is no number to set and no limit but the memory that the owner gives to tugg.

**A machine takes the memory that it uses, not the memory that it could use.** Three machines with 1, 4 and 16 GB took 0.4, 0.5 and 0.7 GB after their start. So a machine may use all that the owner gives, and what it has really taken is counted. macOS gets it back when the machine ends.

**It runs only when it is needed.** Starting takes about a second. It is shut down when nobody has used it for a minute, or at once when a step waits for its memory. Its disk stays, with the environments and caches.

## What tugg places on the Mac

One directory for each installation of tugg, in the home directory of the account that tugg uses. `tugg worker remove` deletes it.

| | From | Size |
|---|---|---|
| [vfkit](https://github.com/crc-org/vfkit), which starts a machine with Apple's framework. It is signed by its makers, as macOS demands | Its makers' release, fetched on the Mac when it is first needed. tugg knows the checksum | 66 MB |
| The part of tugg on the Mac, which starts and ends vfkit, makes the network of the machine and passes connections on | The coordinator brings it along | About 15 MB |
| A disk with Linux and Docker | Made on the Mac when it is first needed, by a container: the image of Docker, and the kernel from Alpine's packages. About a minute | 0.6 GB, and what environments and caches need |

Nobody has to publish the disk, so nobody has to trust one that tugg made.

## Connecting

tugg starts its part on the Mac through the SSH connection that is there, once for each connection to Docker, as it does with [`docker system dial-stdio`](engines.md#docker). From there it goes through a socket that only the account can open. Nothing listens on a network.

vfkit does not pass on that only one direction of a connection was closed, and sending files depends on that. So tugg's part on the Mac and the runner in the machine send blocks with their lengths, and an empty one says that a direction has ended.

## The network of the machine

The machine reaches the network through tugg's part on the Mac, which opens each connection as any program there would. It uses [gvisor-tap-vsock](https://github.com/containers/gvisor-tap-vsock) for this, as Podman does. So the VPN, the proxy and the name servers of the Mac hold for the machine as well. The network that macOS offers to virtual machines goes around them: with a VPN on one Mac, no name was found.

Services that listen only on the Mac itself cannot be reached from the machine, and nobody else can reach the machine.

## When it is cut off

A machine can end at any moment: the Mac restarts, or somebody ends the process. Then this holds, as [for every engine](engines.md#what-every-engine-has-to-hold):

- **A record that was written is there** when the machine starts again. The runner has it on the disk before it says so.
- **Without a record, the step was interrupted.**
- **Images can be damaged.** Docker does not wait until the files of an image are on the disk. After a cut, some were empty, and Docker did not notice. So an environment, an image and the runner count only once everything is written to the disk. This holds for the Docker of every worker, since any of them can lose its power.

## Other workers

**Linux,** such as Ubuntu or Debian: planned next, and not tried. The same disk can be started with KVM, which is a part of Linux. The program for that can run in a container that gets `/dev/kvm` and no other rights, so nothing has to be installed there either. It needs a processor whose virtualization is turned on. Many rented servers do not offer it.

**A Mac with an Intel processor:** Apple's framework and vfkit support it, and it needs a disk for this processor. Not tried. macOS 26 is the last version for these Macs.

Until then, tugg says of such workers that they cannot run a step with `containers = true`. All other steps in containers run on them as always.

## Machines with macOS

Nothing is decided. They are for steps that change the system: they need `root`, set routes or install a service. What is known:

- vfkit starts macOS only for a user who is logged in at the screen. [Tart](https://github.com/openai/tart) 2.43 needs an unlocked keychain for it.
- Apple allows two at a time on one Mac. An image takes about 35 GB.
- Of the operations of an engine, everything has to be built: there is no Docker inside.

They are tried when machines with Linux are in use.

## What was tried

On a laptop with an M2, 24 GB and macOS 27.3, with vfkit 0.6.4, over SSH, under an account that is not logged in, while the screen was locked and other programs were busy:

| Question | Result |
|---|---|
| How long is it until Docker answers? | 1.1 seconds, of which Linux and Docker take 0.4 |
| Does the machine go on without the connection? | Yes |
| How long does the step's own Docker take? | 0.2 to 0.4 seconds |
| Do the tests of the engine pass with the Docker in the machine? | All, also a shutdown and a power cut with a Docker inside |
| Do all of tugg's tests pass in a step's container? | All, in 174 seconds, with a limit of 4 GB, of which 2.8 were used |
| How much longer does a build take than directly on the Mac? | No longer: 7.3 to 8.2 seconds, against 8.6 to 8.9. Each compiled Go's library for its own system, so only the size of it can be compared |
| Does a record survive when the machine is cut off right after it was written? | 6 times out of 6. The last of 8,403 was there |
| Is anything left in the memory afterwards? | No |
| Does it work on macOS 15, with a VPN? | Yes: 0.7 to 1.1 seconds, and names are found |

## What is not known yet

- How fast the network is. Only small files were fetched.
- Whether the clock of the machine is right after the Mac has slept.
- Whether the disk gives back space that was freed inside it.
- Once, connections ended early when they went through an SSH connection shared by several programs. The cause was not found. The tests of the engine run through the connection that tugg uses, so they will show it.
