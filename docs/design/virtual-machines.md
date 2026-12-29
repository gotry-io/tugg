# Virtual machines

Built for Macs with Apple silicon. [Other workers](#other-workers) come later. The decision is [ADR 0008](../adr/0008-virtual-machines-for-what-containers-cannot-do.md).

Some steps start containers themselves: tests with a database in a container, `docker compose`, the tests of tugg. The Docker that such a step uses must not be the one of the machine's owner. So it gets one of its own, inside a virtual machine on the worker.

Others start none, but need all rights over a Linux: they set up networks, use WireGuard, mount something or make namespaces. No container on the owner's Docker gets these rights. The same virtual machine gives them.

## What a project says

A project says what it needs, not which engine gives it.

```toml
[environment]
containers = true          # its commands start containers, or need all rights over a Linux
```

Nobody can see this in the files of a project, so it has to say it. The rest of the environment is [recognized](recognition.md) as always, unless the project names an `image`.

- **Docker is at the usual place,** `/var/run/docker.sock`, and it is empty each time. The commands `docker` and `docker compose` are there too, unless the image has its own.
- **It sees the step's files.** `docker run -v $PWD:/data` works, and so does a port on `localhost`, as on one's own computer.
- **Images are fetched each time,** because it is empty. An image needs its registry then.
- **A command that runs as root has all rights,** over the machine and not over the worker. It can send raw packets, which a step in a container cannot. The kernel has WireGuard, nftables and what `tc` needs to slow a network down.
- **It counts as having used the network,** unless `network = false`. With all rights, a command could send something without being [noticed](runner.md#watching-the-network). So one that was interrupted runs again by itself only if it is declared `repeatable`.
- **One process can open 524,288 files,** as many as systemd allows a service.
- **All other keys mean what they always mean.** Installing, caches, limits, logs and records are the same.

A task goes only to workers that can give this. If none can, it ends at once, and tugg says what is missing.

## What a worker needs

A Mac with Apple silicon and macOS 13 or later that runs containers already. There is nothing to install and nothing to say: `tugg worker add` finds out, and `tugg status` shows `VMs`. A worker that was added by an older version of tugg is asked once. No administrator is asked, and nobody has to be logged in at the screen.

## Machines on demand

A machine runs Linux with a Docker, and tugg uses that Docker as if it were one more worker. So the environments, the files, the caches, the runner and the records work as everywhere. People see only the Mac: a machine has no name for them, and its steps are shown as steps of the Mac.

A step with `containers = true` runs there in a container that has all rights, but only over that machine. Before the command, the [runner](runner.md) starts a second Docker inside this container:

| | Follows from it |
|---|---|
| Its data are in a volume of the attempt | It is empty each time, and is deleted with the attempt |
| It sees the files of the step's container | Paths mean the same for the command and for its containers |
| It uses the network of the step's container | The runner [sees](runner.md#watching-the-network) what its containers send, too, and which names they look up |
| It is under the memory limit of the step's container | The limit holds for the step and its containers together |
| It is a process of the step's container | It ends with the step, however that ends |

The time until this Docker answers does not count as time of the command. If it does not answer within 30 seconds, the step could not be run.

**One for each step that runs.** A step takes a machine that has nothing to do, one with its environment first. If there is none, tugg makes another one. There is no number to set: the memory that the owner gives to tugg is the limit, and the 16 steps that [any worker runs at once](assignment.md#side-by-side-on-one-machine).

**It runs as long as its step.** Starting takes about a second and ending half of one. A machine gives no memory back before it ends, so one that waited for another step would keep others from theirs. Its disk stays, with the environments and caches. One that no step has used for two weeks is deleted, since all of it can be made again.

**A machine takes the memory that it uses, not the memory that it could use.** Three machines with 1, 4 and 16 GB took 0.4, 0.5 and 0.7 GB after their start. So a machine may use all that the owner gives, and what it takes is counted:

| Memory | How much |
|---|---|
| For Linux and Docker in the machine | 512 MB, as long as it runs |
| For the step and its containers | [What every step gets](assignment.md#memory-is-lent), with one difference: up to 2 GB more than it needs are lent, not everything that is free. When it uses more, it gets more |
| What the machine has taken and the step does not use any more | It stays with the step until the machine ends, since the Mac does not get it back |

The difference is there because Linux fills the memory it may use with files, which the Mac would not see again.

**Machines that nobody needs end.** The coordinator ends them when a step is over, and looks for others when it has started or a Mac answers again. When there is no coordinator, tugg's part on the Mac ends a machine in which nothing has run for a minute. When that part is gone as well, the machine turns itself off after a minute.

A request to end a machine can arrive late, when the coordinator that made it was killed and the next one already has a step there. So each use of a machine has a name of its own, and a request to end it says which one it means. One for an earlier use does nothing.

## What tugg places on the Mac

One directory for each installation of tugg, `~/.tugg/<installation>` in the home directory of the account that tugg uses. `tugg worker remove` deletes it. It is made when a step first needs it, and is left out of the backups of Time Machine.

| | From | Size |
|---|---|---|
| [vfkit](https://github.com/crc-org/vfkit), which starts a machine with Apple's framework. It is signed by its makers, as macOS demands | Its makers' release, fetched on the Mac when it is first needed. tugg knows the checksum | 64 MB |
| The part of tugg on the Mac, which starts and ends vfkit, makes the network of the machine and passes connections on | The coordinator brings it along | 12 MB |
| [The runner](runner.md), which is the first program in the machine too: it starts Docker, sets the clock and ends the machine | The coordinator brings it along | 4 MB |
| A disk with Linux and Docker | Made on the Mac when it is first needed, by a container: the image of Docker, whose checksum tugg knows, and the kernel from Alpine's packages. About a minute | 0.5 GB |
| A disk for each machine that was ever needed at the same time | Empty at first | What environments, caches and files need |

Nobody has to publish the disk, so nobody has to trust one that tugg made.

## Connecting

tugg starts its part on the Mac through SSH, once for each connection to Docker, as it does with [`docker system dial-stdio`](engines.md#docker). From there it goes through a socket that only the account can open. Nothing listens on a network. Each machine that runs has an SSH connection of its own, because an SSH server allows only about ten uses of one at the same time.

vfkit does not pass on that only one direction of a connection was closed, and sending files depends on that. So tugg's part on the Mac and the runner in the machine send blocks with their lengths, and an empty one says that a direction has ended.

## The network of the machine

The machine reaches the network through tugg's part on the Mac, which opens each connection as any program there would. It uses [gvisor-tap-vsock](https://github.com/containers/gvisor-tap-vsock) for this, as Podman does. So the VPN, the proxy and the name servers of the Mac hold for the machine as well. The network that macOS offers to virtual machines goes around them: with a VPN on one Mac, no name was found. It is as fast as that of the Mac: 11.5 MB/s inside and 10.1 outside, one after the other.

Services that listen only on the Mac itself cannot be reached from the machine, and nobody else can reach the machine.

## When it is cut off

A machine can end at any moment: the Mac restarts, or somebody ends the process. Then this holds, as [for every engine](engines.md#what-every-engine-has-to-hold):

- **A record that was written is there** when the machine starts again. The runner has it on the disk before it says so.
- **Without a record, the step was interrupted.**
- **Images do not survive.** Docker does not wait until the files of an image are on the disk. After a cut, some were empty, and Docker did not notice. So the machine keeps a mark on its disk from the start of Docker until Docker has ended and everything is written. A machine that finds the mark when it starts was cut off. It deletes all but the volumes, and what the next step needs is fetched and made again. The volumes have the records, the caches and the files of the projects, which are checked with each use.

## Other workers

**Linux,** such as Ubuntu or Debian: planned next, and not tried. The same disk can be started with KVM, which is a part of Linux. The program for that can run in a container that gets `/dev/kvm` and no other rights, so nothing has to be installed there either. It needs a processor whose virtualization is turned on. Many rented servers do not offer it.

**A Mac with an Intel processor:** Apple's framework and vfkit support it, and it needs a disk for this processor. Not tried. macOS 26 is the last version for these Macs.

Until then, tugg says of such workers that they cannot run a step with `containers = true`. All other steps in containers run on them as always.

## Machines with macOS

Nothing is decided. They are for steps that change the system: they need `root`, set routes or install a service. What is known:

- **Its setup needs nobody at the screen.** With macOS 27 on the Mac and in the machine, Apple's framework makes the first account and turns SSH on ([`VZMacGuestProvisioningOptions`](https://developer.apple.com/videos/play/wwdc2026/224/)). [UTM](https://github.com/utmapp/UTM/pull/7881) reports that this account is an administrator. The manual of vfkit 0.6.4 does not mention it, so tugg would need a small program of its own.
- **The account that starts it needs a keychain.** Tried on a laptop with macOS 27.3, over SSH, with an empty disk: it started under the account of its owner, who was logged in, with the lid closed and the screen locked. Under an account that had never logged in at the screen, macOS refused (`VZErrorDomain` -9, "Failed to create new HostKey"). [Tart](https://github.com/openai/tart/blob/main/docs/faq.md) says the same. Whether it starts after the Mac has restarted and before its owner logs in was not tried.
- Apple allows two at a time on one Mac, and each needs at least 4 GB of memory. An image takes about 35 GB.
- Of the operations of an engine, everything has to be built: there is no Docker inside.

They are tried when machines with Linux are in use.

## What was measured

Before it was built, on a laptop with an M2, 24 GB and macOS 27.3, with vfkit 0.6.4, over SSH, under an account that is not logged in, while the screen was locked and other programs were busy:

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

With tugg, on a desktop with an M4, 16 GB and macOS 15.8, December 2026:

| Question | Result |
|---|---|
| How long does a command take that does nothing? | 2.3 to 2.7 seconds, from the command line to its end. In a container without a machine it is half a second |
| How long does the first one take, when nothing is there? | 1.5 minutes. On a laptop that was busy, 4.5 minutes |
| Does the disk give back space that was freed inside it? | Yes. After 600 MB were freed, it took 1.1 instead of 1.8 GB |
| Is a machine slower when the coordinator is a service of macOS? | No |
| Does it reach other machines of the local network then? | Yes |

`TUGG_TEST_VIRTUAL=local go test -run TestVirtualMachines ./cmd/tugg` tests all of it with real machines on this Mac, and does harm to them at random moments.

## What is not known yet

- Whether the clock of the machine is right after the Mac has slept. tugg sets it every two seconds, but nobody has looked.
