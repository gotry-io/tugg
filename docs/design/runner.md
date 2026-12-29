# The runner

The runner is a small program of tugg that runs inside containers on a worker. It receives files, starts a step's command, and writes down how the command ended. With it, the engine has less to do, and tugg does not depend on how an engine describes an ending.

It is a static Linux executable, so it works in every image, also in one without a shell. The project chooses the image; the runner is added to it.

There is one for macOS too, which works [on the Mac itself](macos.md). It is made of the same parts and does the same, but for what the kernel does for a container: there the runner also makes the sandbox, watches the memory and ends what a step leaves behind. What this document says of containers holds for it as well, unless it says something else.

## How it gets to a worker

The coordinator's executable contains the runner for each processor architecture. When a worker does not have the runner of this version, the coordinator hands it to the engine as an image that holds this one file. No registry is involved, and the versions of the coordinator and the runner always match. The runner copies itself into the project's store, from where every step can start it.

It is 3.5 MB. A prototype of 2.9 MB took 0.2 seconds to hand over.

## What it does

| Mode | Container | Work |
|---|---|---|
| Receive | Its own, for as long as files are sent | Gets the list of a step's files, answers with the checksums it lacks, stores the contents that follow and checks each |
| Run | The step's | Places the files, starts the command, enforces the time limit, watches the network, writes the ending |
| Send | Its own, for as long as files are sent | Sends the step's output files, which it stored when the command had ended |
| Speed | Its own, for a moment | Compresses a megabyte of text again and again for a fifth of a second, and says how fast the best try was. It runs when a worker is added, and when a worker is used the first time after an upgrade |

| Machine | A [virtual machine](virtual-machines.md), as its first program | Starts Docker and passes connections on to it, sets the clock, keeps to the free space of the Mac, and ends the machine |

For a step with `containers = true`, it starts a Docker inside the step's container before the command.

Nothing of it runs when there is no task.

## Files

A project has a store on the worker: a volume with every file under its checksum. Receiving adds what is missing. A step sees the store read-only and gets copies in `/work`, made with the time of placing ([why](steps.md#files)). Each copy is checked against its checksum. If one is wrong, for example after a power cut, the command is not started, and the record names what has to be sent again.

Then the files are put [in a new Git index](project-file.md), if the project wants that. Settings in the environment can make Git start other programs, so it runs like the step's command, with no more rights and no more time.

Each attempt has a small volume of its own for its description, its record and its outputs. A step does not see those of another one.

Measured in December 2026 between two computers in one house, over SSH:

| Project | Sending everything | Nothing changed | 3 files changed | Placing the files |
|---|---|---|---|---|
| 1,457 files, 19 MB | 0.73 s | 0.17 s | 0.16 s | 0.04 s |
| 3,658 files, 37 MB | 1.16 s | 0.19 s | 0.16 s | 0.10 s |

Copying everything into the container through Docker took 1.07 seconds for the first project, every time.

The store is a cache. Files unused for longest go first when it reaches its size limit.

## The ending

When the command has ended, the runner writes one small record and waits until it is on disk:

- the exit code, or why the command could not be started;
- whether the time limit or a full disk ended it;
- how many processes the memory limit ended, as the kernel counted them;
- which declared outputs are missing;
- whether it used the network;
- the list of output files with their checksums;
- what the step used: how long it ran, its processor time, and the most memory it held, also what was swapped out, but without the files that the kernel keeps in memory. [Assignment](assignment.md) needs these.

**Without this record, a step has not run to its end,** whatever the engine reports. A shutdown, a power cut and an engine that asks containers to stop all leave no record. Tested: a program that answers such a request with exit code 0 was stopped half way, and no record existed.

- When the command has ended, the runner ends every process it left behind, and waits 50 milliseconds before it writes. A machine that shuts down may ask all processes at once to stop, and a command that is quicker than the runner would look as if it had ended by itself.
- A container that somebody starts a second time does not run the command again.

The record is written by a program in the same container as the step's command. It guards against accidents, not against a command that forges it on purpose.

## Watching the network

While the command runs, the runner looks at the container's network card and notes whether a packet leaves, where the first one goes, and which names are looked up. Traffic inside the container does not pass the card, so a test that talks to a server it has started itself counts as not using the network. Messages the kernel sends on its own do not count either.

An interrupted step leaves no record, so there is a note besides it. It is on disk before the command starts, and the first packet is added at once. No note means that the command was not started. If the first packet cannot be noted, the runner ends the step. A power cut in the same moment can lose the note.

A Mac offers nothing that could be watched. There a step without `network = true` has no network, and any other one counts as having used it.

Watching needs a right that the runner has and the command does not get, since with it a command could also send something without being noticed. A command with [a virtual machine of its own](virtual-machines.md) has all rights, this one too. There, and where the runner cannot watch, it says so, and the step counts as having used the network.

The tests of the engine boundary repeat the main cases. A prototype was tried in 13 situations, among them: 500 MB inside the container over IPv4, IPv6 and its own address; the tests of a project that start web servers; one name lookup after 500 MB inside; an address that never answers; one ping; the right to watch taken away. All were told apart correctly. [Why this matters](../adr/0006-the-network-is-watched.md).

## Limits

- **Time.** The runner ends the command and everything it started when the limit is reached, also while nobody is connected.
- **Disk.** Twice a second it looks at the free space where the volumes are, and ends the command when too little is left. On a Mac this is the disk of the virtual machine in which the engine runs.
- **Log.** It passes on the first half of the limit as it comes. Of the rest it keeps the last part, and shows that when the command has ended, with a line that says how much is missing. The reason for a failure is usually at the end.
- **Memory** is limited by the engine, and the limit can [change while the step runs](assignment.md#memory-is-lent). On a Mac the runner does it, by looking twice a second. When the limit has ended one of the command's processes, the step cannot succeed, and the runner ends the rest within half a second. The runner asks the kernel to end the command's processes before itself, so there is a record that says so. Some old kernels do not say it; then the record is marked as unsure, and [the engine is asked](engines.md#docker).

## Comparable products

Read in December 2026.

| Product | What it adds |
|---|---|
| Tekton | An `entrypoint` program that starts the command of every step, and writes a file when it has ended |
| Argo Workflows | The `emissary`, which starts the command in the container |
| Dagger | An `init` program in its containers |
| GitLab Runner | A helper image that fetches files, caches and artifacts before and after the job, in a container of its own |

tugg does both: it starts the command like the first three, and moves files like the last. GitLab and Tekton take their programs from a registry; tugg brings its own along.
