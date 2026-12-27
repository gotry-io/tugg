# The runner

The runner is a small program of tugg that runs inside containers on a worker. It receives files, starts a step's command, and writes down how the command ended. With it, the engine has less to do, and tugg does not depend on how an engine describes an ending.

It is a static Linux executable, so it works in every image, also in one without a shell. The project chooses the image; the runner is added to it.

## How it gets to a worker

The coordinator's executable contains the runner for each processor architecture. When a worker does not have the runner of this version, the coordinator hands it to the engine as an image that holds this one file. No registry is involved, and the versions of the coordinator and the runner always match. The runner copies itself into the project's store, from where every step can start it.

A prototype was 2.9 MB, 1.3 MB compressed, and took 0.2 seconds to hand over.

## What it does

| Mode | Container | Work |
|---|---|---|
| Receive | Its own, for as long as files are sent | Gets the list of a step's files, answers with the checksums it lacks, stores the contents that follow and checks each |
| Run | The step's | Places the files, starts the command, enforces the time limit, watches the network, writes the ending |
| Send | Its own, for as long as files are sent | Sends the step's output files, which it stored when the command had ended |
| Measure | Its own, for a moment | A short calculation that shows how fast the machine is right now |

Nothing of it runs when there is no task.

## Files

A project has a store on the worker: a volume with every file under its checksum. Receiving adds what is missing. A step sees the store read-only and gets copies in `/work`, made with the time of placing ([why](steps.md#files)).

Measured in December 2026 between two computers in one house, over SSH:

| Project | Sending everything | Nothing changed | 3 files changed | Placing the files |
|---|---|---|---|---|
| 1,457 files, 19 MB | 0.73 s | 0.17 s | 0.16 s | 0.04 s |
| 3,658 files, 37 MB | 1.16 s | 0.19 s | 0.16 s | 0.10 s |

Copying everything into the container through Docker took 1.07 seconds for the first project, every time.

The store is a cache. Files unused for longest go first when it reaches its size limit, and a file whose checksum does not match is received again.

## The ending

When the command has ended, the runner writes one small record and waits until it is on disk:

- the exit code, or that there was none;
- whether the time limit or a full disk ended it;
- how many processes the memory limit ended, as the kernel counted them;
- whether it used the network;
- the list of output files with their checksums;
- what the step used: processor time, processors kept busy, highest memory use. [Assignment](assignment.md) needs these.

**Without this record, a step has not run to its end,** whatever the engine reports. A shutdown, a power cut and an engine that asks containers to stop all leave no record. Tested: a program that answers such a request with exit code 0 was stopped half way, and no record existed.

The record is written by a program in the same container as the step's command. It guards against accidents, not against a command that forges it on purpose.

## Watching the network

While the command runs, the runner looks at the container's network card and notes whether a packet leaves, where the first one goes, and which names are looked up. Traffic inside the container does not pass the card, so a test that talks to a server it has started itself counts as not using the network. Messages the kernel sends on its own do not count either.

The first packet is noted on disk at once, because an interrupted step leaves no record. A power cut in the same moment can lose the note.

Watching needs a right that the runner has and the command does not get. If the runner cannot watch, it says so, and the step counts as having used the network.

Tested with a prototype in 13 situations, among them: 500 MB inside the container over IPv4, IPv6 and its own address; the tests of a project that start web servers; one name lookup after 500 MB inside; an address that never answers; one ping; the right to watch taken away. All were told apart correctly. [Why this matters](../adr/0006-the-network-is-watched.md).

## The time limit

The runner ends the command and everything it started when the limit is reached, also while nobody is connected. Tested with the connection cut before the limit.

## Comparable products

Read in December 2026.

| Product | What it adds |
|---|---|
| Tekton | An `entrypoint` program that starts the command of every step, and writes a file when it has ended |
| Argo Workflows | The `emissary`, which starts the command in the container |
| Dagger | An `init` program in its containers |
| GitLab Runner | A helper image that fetches files, caches and artifacts before and after the job, in a container of its own |

tugg does both: it starts the command like the first three, and moves files like the last. GitLab and Tekton take their programs from a registry; tugg brings its own along.
