# 0008: Virtual machines for what containers cannot do

Status: accepted

## Context

Two kinds of commands can run neither in a task's container nor in [the sandbox on a Mac](0009-macos-commands-run-in-the-systems-sandbox.md):

- those that start containers themselves, such as the tests of tugg, since a task never gets the engine's socket;
- those that change macOS: they need `root`, set routes, install a service or try an installer.

Without a way for them, people keep a second tool, which knows nothing of what tugg runs on the same machine.

## Decision

A project whose commands start containers says `containers = true`. Its steps run in a virtual machine with Linux, at first on Macs with Apple silicon. tugg starts a machine for each such step that runs, ends it with the step, and keeps its disk for later ones. A step runs there in a container with a Docker of its own inside, which is empty each time.

tugg fetches [vfkit](https://github.com/crc-org/vfkit) to start it when a step first needs it, and connects it to the network with the library [gvisor-tap-vsock](https://github.com/containers/gvisor-tap-vsock). The owner of the Mac installs nothing.

Machines with macOS are [ADR 0011](0011-steps-that-change-macos-get-a-mac-of-their-own.md).

## Rationale

- Everything the container promises still holds: the same environment everywhere, nothing left over, a memory limit, no files of the owner.
- What a container with all rights can take over is a machine that holds nothing of the owner.
- The machine is one more Docker to tugg. Environments, files, caches, logs and records need nothing new.
- It was [tried](../design/virtual-machines.md#what-was-measured): about a second to start, no slower than the Mac itself, and no user has to be logged in.
- vfkit is one signed file, and both are under the Apache license. Podman uses the two together on Macs.

## Alternatives

What starts the machine, as of December 2026:

- **Tart** 2.43: also starts macOS and keeps images in a registry. The owner has to install it. Its license, FSL 1.1, forbids competing products.
- **Apple's `container`** 1.8: a small machine for each container. It needs macOS 26 and an installer with the rights of an administrator.
- **Lima** 2.3: made for machines that people work in. It uses the same framework, and brings more than is needed here.
- **Machines of OrbStack:** they share one kernel with the owner's containers, so they keep nothing apart.
- **A program of our own with Apple's framework:** it would need a signature too, and builds again what vfkit has.

How the machine reaches the network:

- **The network that macOS offers to virtual machines:** less to bring along. It goes around the VPN or proxy of the Mac, and with one of them no name was found.

How a step gets a Docker:

- **Handing over the engine's socket, or a container with all rights on the owner's engine:** either can take over the machine that the owner's containers share. GitLab documents this for its runners.
- **A machine that goes on for a minute, for the next step:** saves about a second. It gives no memory back meanwhile, so others wait for memory that nobody uses.
- **A machine that is deleted after each step:** the strongest separation. Each one would need the files, caches and environments again, or they would have to become disks, which only one running machine can write to.
- **A second container with the Docker beside the step's:** GitLab does this. Paths then mean something else to the command and to its containers, and two memory limits have to be kept.
- **The machine's own Docker:** a step would find what others have left, and could change what belongs to tugg.

## Consequences

- Hard rule 4 allows a step to have a Docker of its own in a virtual machine.
- On a Mac, tugg places files outside of an engine, in a directory of its own in the account it uses. Before, this was so only in the accounts for steps on macOS ([ADR 0004](0004-nothing-installed-on-workers.md)).
- The program `tugg` grows by 5 MB. With vfkit inside it would be 20 more, for everybody, although few need it.
- Workers with Linux and Macs with an Intel processor cannot run such steps yet. [Nothing in the design is against it](../design/virtual-machines.md#other-workers).
- A second machine on a Mac makes its own environments and takes its own space on the disk.
- The images that a step's containers use are fetched for each step.
