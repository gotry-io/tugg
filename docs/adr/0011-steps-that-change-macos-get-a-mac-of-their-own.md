# 0011: Steps that change macOS get a Mac of their own

Status: accepted

## Context

Some commands need `root` on macOS, set routes, load services or try an installer. [The sandbox](0009-macos-commands-run-in-the-systems-sandbox.md) forbids this, because it runs on the owner's Mac. [ADR 0008](0008-virtual-machines-for-what-containers-cannot-do.md) left machines with macOS to a decision of their own. Until now such tests run on GitHub's machines or on the owner's Mac, where they change its network.

## Decision

A project says `changes-system = true`. Each of its steps runs in a virtual machine with macOS, which is copied from the environment before the step and deleted after it.

- **The system is made on the Mac,** once and with the owner's consent, from Apple's own installer.
- **System Integrity Protection is off,** and what no command needs is turned off or removed. A project that needs the system as Apple installs it says `sip = true`.
- **The compilers are those of the Mac,** which the machine can read and not change.
- **tugg's own program starts it,** through Apple's framework, without a compiler of Apple's.

Details: [macos-machines.md](../design/macos-machines.md).

## Rationale

- It was tried from the installer to the tests of a real project, without anybody at the screen.
- A new Mac for each step costs 5 seconds. So there is no reason to use one twice, to clean one up, or to keep one waiting, which would hold at least 4 GB.
- With the protection off, a machine starts in 5 seconds and not 8, and its own processes hold 0.3 GB and not 1.1. With it on, macOS starts every service whatever the settings say. Anka turns it off as well.
- The machine holds nothing of the owner, so what the protection would guard there is deleted with the step.
- With the compilers of the Mac, the image is 20 GB. A public one with Xcode is 94, and would need another one for each Xcode.

## Alternatives

- **The protection on for everybody:** nearer to the Macs of users, and slower for all. Most tests do not touch what it guards. Those that do can say so.
- **Turning it off never:** no parts of Apple's framework that are not public. It stays possible, since tugg falls back to it when the screens of a later macOS are unknown.
- **Removing files of the system too:** about 3 GB more. It needs the signature of the system's volume turned off, and the old state could not be deleted even as `root`.
- **Ready images from a registry,** as Tart does, or one of tugg's own, made smaller: about 15 GB to fetch and not 26, and no preparation. Apple's license for macOS 27 does not allow redistributing it (section 2), and people would have to trust whoever made the image.
- **Tart itself:** its license forbids competing products, and the owner would have to install it.
- **vfkit,** which starts the machines with Linux: its manual has no way to install macOS or to make the first account.
- **A program in Objective-C or Swift:** has to be compiled on a Mac, by the release or by each worker.
- **Shared directories for the project's files and caches:** simplest, and 15 times slower for many small files.
- **Saving a running machine and restoring it:** would save some seconds. It fails while the screen is locked.

## Consequences

- A worker needs macOS 27, 27 GB of disk, and an owner who is logged in.
- Two at once on one Mac, since Apple allows no more.
- A step takes at least 4 GB of memory from its beginning to its end.
- Tests through `xcodebuild` and tests of a user interface need somebody logged in at the screen of the machine. That is not part of this.
- Preparing the smaller system depends on screens of Apple's recovery system, and has to be looked at with each new macOS.
- `purego` is a new dependency of tugg's part on the Mac.
