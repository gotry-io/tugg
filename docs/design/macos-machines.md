# Machines with macOS

The [engine](#in-the-terms-of-an-engine) and the preparation of its systems are built. What a project says is not. The decision is [ADR 0011](../adr/0011-steps-that-change-macos-get-a-mac-of-their-own.md).

Some commands change the system they run on. They need `root`, set routes, load a service with `launchctl`, or try an installer. [The sandbox](macos.md) keeps a step from all of this, because it runs on the owner's Mac. So such a step gets a Mac of its own: a virtual machine with macOS, which is deleted when the step has ended.

## What a project says

```toml
[environment]
system = "macos"
changes-system = true      # its commands need root, set routes or install services
xcode = "27.2"
caches = ["target"]

[[environment.install]]
run = "curl -sSf https://sh.rustup.rs | sh -s -- -y"
```

| Key | Meaning | Without it |
|---|---|---|
| `changes-system` | Each command gets a macOS that it may change | The sandbox on the Mac |
| `sip` | `true`: System Integrity Protection is on, as on the Macs of most people | [It is off](#the-system-in-the-machine) |

Nobody can see in the files of a project what its commands do to a system, so it has to say it. The other keys mean what they mean [in the sandbox](macos.md#what-a-project-says), with these differences:

- **`network`:** yes, unless it says `false`, and then it counts as having used it. macOS itself talks to the network all the time, so nobody could tell who it was.
- **`outside-sandbox`** is an error here, because there is no sandbox.
- **`install`** may change the system too, for example with `sudo installer`. What it leaves anywhere on the disk is a part of the environment.

**A command finds** a Mac that is new each time:

- It runs in `~/work`, under an account that is an administrator. `sudo` asks for no password.
- The compilers are those of the Mac, [as in the sandbox](macos.md#a-step-in-the-sandbox): the Command Line Tools, or the Xcode that it names. Homebrew is not there. A project can install it.
- One process can open as many files as macOS allows. Over SSH it would be 256, which is too few for some tests.
- Its disk has 256 GB, and takes only the space of what is written to it. The clock shows UTC. It does not fetch updates, index files or sleep.
- Nobody is logged in at a screen.

## What does not work

| | Why |
|---|---|
| `xcodebuild test`, tests of a user interface, simulators | Xcode's service for tests is only there when somebody is logged in at the screen. Building works, and so does `swift test` |
| Programs for Intel processors | Rosetta is not in the machine |
| More than two at once on one Mac | Apple's license allows two, and macOS refuses a third |

## What a Mac needs

Apple silicon, macOS 27 or later, and the Command Line Tools or an Xcode. Its owner has to be logged in; the screen may be locked and the lid closed. The disk needs 60 GB free while the system is prepared, and about 27 afterwards. [What its owner gives](project-file.md#what-tugg-may-use) has to be 4 GB of memory or more.

```bash
tugg worker add mac.example.com --macos-machine
```

Unlike [machines with Linux](virtual-machines.md), these are not simply there when a step needs one, because the first one takes long and a lot of space. tugg says what it is about to fetch, and asks; `--yes` answers beforehand. Then it needs nobody:

| | On a laptop with an M2 |
|---|---|
| The installer comes from Apple, 26 GB | 15 minutes in several parts at once. In one part it would have been 1.6 hours |
| macOS installs it, as on a new Mac | 4 minutes |
| The first start makes the account and turns on SSH, which [macOS 27 offers](https://developer.apple.com/videos/play/wwdc2026/224/) | 22 seconds |
| [The system is made smaller](#the-system-in-the-machine) | 3 minutes |

The installer is deleted afterwards. If macOS cannot be installed, tugg tries it three times, because on a busy Mac Apple's installer can lose the machine. If the preparation breaks off, the same command goes on with what has come from Apple, and an older system stays in use until the new one is complete.

tugg takes the newest macOS that the Mac can run. It stays as it is until the same command is given again, since a new version would change the results of all projects. `tugg status` says when the Mac itself has a newer one.

A Mac can offer this beside containers and [the sandbox](macos.md#what-a-worker-offers), or alone.

`tugg worker remove` deletes all of it.

## The system in the machine

There are two, and the second one is a copy of the first, so both together hardly take more space than one.

| | As Apple installs it | Made smaller |
|---|---|---|
| For | `sip = true` | All others |
| System Integrity Protection | On | Off |
| From the start until a command can run | 8 seconds | 5 seconds |
| Processes | 206 | 57 |
| Memory that they hold | 1.1 GB | 0.3 GB |
| Until it has shut down | 5 to 6 seconds | 0.2 seconds |
| On the disk | 26 GB | 19.7 GB |

About 360 services are turned off: those for iCloud, Siri, photos, printing, the screen and others that no command needs. What stays is a list in tugg: accounts, network and names, certificates, disks, logs, installing, `launchctl`. With the protection on, macOS writes down that a service is off and starts it all the same. That is why the protection has to go. Most of the space that was saved is Rosetta. The volume with the system keeps Apple's signature.

**What is different with the protection off:** a command can do things that macOS refuses on most Macs, such as changing files of the system or looking into its processes. A test that expects such a refusal needs `sip = true`. So does an installer that has to prove itself on a Mac like those of its users.

**How it is turned off.** Apple allows it only in the recovery system, by hand. So tugg starts the machine there and presses the keys. It recognizes the first ones by how bright they are, and in the end asks the system itself (`csrutil status`). The recovery system asks for the password of the machine's account, which is random. It stays beside the system, where only the Mac's owner can read it. For the keys and the screen it uses parts of Apple's framework that are not public. The screen is seen through a server inside the framework, which listens on the network for these two minutes, with a random password. It shows a recovery system without anything of the owner.

A later macOS can have other screens. tugg tries it twice, with more time for each screen. If that does not succeed, the system stays as Apple installs it, all steps run in that one, and `tugg worker add` and `tugg status` say so. The same command tries it again, without fetching or installing anything. Only the preparation uses parts that are not public. Steps never do.

## A step in its machine

An attempt is a machine. There is none that waits, and none is used twice.

1. **Copies.** The disk of the environment and those of the caches are copied. On the Mac's file system this takes no time and no space until something is written.
2. **Start.** tugg's part on the Mac starts the machine and reaches it through its own network, with a key that only this installation has.
3. **Files.** The project's files are on the Mac already, under their checksums. They go into the machine as one stream, and the [runner](runner.md) there checks and places them.
4. **The command** runs, with the runner beside it, as everywhere. If the coordinator loses its connection, all goes on.
5. **The end.** The runner sends the record and the outputs to the Mac. The log is there already. Then the machine shuts down, and the attempt has ended. If the machine ends before its record is on the Mac, the step was interrupted.
6. **What is left.** The caches take the place of the old ones, and the machine's disk is deleted.

For an [environment](steps.md) it is the same, but the disk is kept as the environment. What the runner had in the machine is deleted before the next step begins there, so no record of an old attempt can be taken for a new one. The first environment for an Xcode also accepts its license and runs its first launch, 18 seconds.

**Caches** are disks, one for each. If two steps of a project run at once, each has a copy, and the one that ends last is kept. If a machine was cut off, its copies are deleted and the old ones stay, so no cache is ever half written. One that cannot be read is deleted before the command has begun, and the step starts again with an empty one.

Directories below the project count as caches of its own here, so they are on a disk too. The machine finds one by the name of its partition, since macOS numbers disks in any order. The first time, the machine takes it for a USB stick: what macOS formats on a built-in disk, it encrypts for this one machine, and no other can read it. On a stick it does not, and from then on it is a built-in disk.

**Nothing but the compilers is a shared directory.** The Mac shows them to the machine, and nobody there can write to them. For many small files such directories are too slow:

| 4,000 files, 51 MB | Shared directory | Disk of the machine |
|---|---|---|
| Writing | 12.7 s | 0.8 s |
| Reading, one after the other | 6.3 s | |
| Looking at the date of each | 1.08 s | 0.007 s |

## Memory

A machine with macOS takes nearly all the memory it was given soon after its start, and gives none back before it ends. So all of it is set aside, and nothing can be [lent or taken back](assignment.md#memory-is-lent):

| The command | The machine has |
|---|---|
| Says `memory` | That, and 1 GB for macOS. The runner ends a command that uses more, and it has failed |
| Ran before | The most that it held, a fifth more, and 1 GB for macOS |
| Never ran | 8 GB, or what is free if that is less |

It is never less than 4 GB, since macOS does not start with less. When a command without `memory` needs more, macOS in the machine compresses and swaps, so it gets slower. When it holds three times what it was given, the runner ends it, and tugg ends with 125.

Such a step takes from [the one amount](assignment.md#side-by-side-on-one-machine) that all steps on the Mac share. It waits until enough of it is free. If two machines run already, the next step waits as well. macOS counts those of other programs too, so tugg asks again every 2 seconds, and `tugg status` says for what it waits.

The other limits are [the usual ones](assignment.md#limits-of-one-step). Free space is watched on the Mac, because the machine cannot see it.

## The network

It is [that of the machines with Linux](virtual-machines.md#the-network-of-the-machine): tugg's part on the Mac opens each connection, so the VPN, the proxy and the name servers of the Mac hold for the machine as well. Each machine is alone in its network and has the same fixed address there. Asking for one, as usual, took about 10 seconds longer.

With `network = false` this part opens nothing, so nothing leaves, whatever a command with all rights does.

## What starts it

tugg's own part on the Mac, which speaks to Apple's framework directly. [vfkit](virtual-machines.md#what-tugg-places-on-the-mac) can start macOS, but its manual (0.6.4) has nothing for installing it, making the first account or the recovery system.

It is written in Go like the rest and calls the framework through [purego](https://github.com/ebitengine/purego) (Apache license), so building tugg needs neither a Mac nor Apple's compiler. macOS lets a program start machines only if its signature says so. A signature without a name is enough, and the Mac makes it itself with `codesign`, which every Mac has.

## In the terms of an engine

To tugg it is one more [engine](engines.md), which shares its protocol and most of its code with the sandbox. It passes the same tests, with two differences that lie in macOS: the limit of memory cannot change while an attempt runs, and an attempt with the network counts as having used it. Where macOS refuses a machine because two run already, the engine says that it is full, and the attempt has not begun.

The tests run where `TUGG_TEST_MACHINES` names a Mac and the directory of its prepared system, such as `mac.example.com:.tugg/<installation>-macos/system`. They use a copy. `TUGG_TEST_PREPARE` names a Mac and an installer on it, such as `mac.example.com:Downloads/restore.ipsw`, for the test of the preparation. It takes about 15 minutes and has to run once with each new macOS.

A step that says `changes-system` gets another identity than one in the sandbox, and so does one with `sip = true`. The version of macOS in the machine is part of it.

## What was measured

In December 2026, on a laptop with an M2, 24 GB and macOS 27.3, over SSH, with the lid closed and the screen locked:

| Question | Result |
|---|---|
| Does it work without anybody at the screen? | Yes, from the installer to the finished system. The part with the recovery system succeeded 2 times out of 2, both at the same time |
| How long is it until a command can run? | 5.2 seconds in a new copy. While the laptop was busy, 6 to 8 |
| Do tests pass that make network interfaces, set routes and forward packets? | Yes, those of a real project in Rust, and also the whole way of installing, reloading and removing its service |
| And the other tests of that project? | 842 of 843. The last one fails on the laptop itself as well |
| Are the shared compilers slower? | For a small Swift package 21 seconds the first time and 5 after that. On the laptop itself 8 and 4 |
| Do two run at once? A third? | Two do. The third is refused with an error that says why |
| Can a program without Apple's compiler start it? | Yes, with purego, and with the network of tugg |
| Can a running state be saved and used again? | Saved yes. Restoring it fails while the screen is locked |

## What is not known yet

- Whether a machine starts after the Mac has restarted and before its owner has logged in. The account needs its keychain.
- Why one start out of five with tugg's network took 21 seconds and not 7.
- Whether the clock in the machine is right after the Mac has slept.

## Comparable products

Read in December 2026.

| Product | What it does |
|---|---|
| [Anka](https://docs.veertu.com/anka/anka-virtualization-cli/getting-started/creating-vms/) 3.10 | Installs macOS by itself, and turns the protection off while doing so |
| [Tart](https://github.com/openai/tart/blob/main/docs/faq.md) | Starts from ready images in a registry, copies them for each job, and also needs an unlocked keychain |
| [company-vm-host](https://github.com/openapi-typescript-infra/company-vm-host) | Gives each job a copy of the caches and keeps it only if the job came to its end. It shares them as directories, except those of Gradle, which break there |

Apple's license for macOS 27 (section 2B) allows two such machines on each Mac that somebody owns, for developing software and testing it. It does not allow offering them to others as a service.
