# Roadmap

Current stage: **1, being built**. It is used by its authors, and [released](design/release.md) as it grows.

| Stage | Tasks | What it adds | Begins |
|---|---|---|---|
| 1 | Tests and builds, on several workers | One environment everywhere, [choosing a machine](design/assignment.md), a queue, reconnecting, and caches that make the next run fast | Now |
| 2 | One command on several workers | Splitting a command into steps that run side by side, skipping those that a change does not touch, moving to another machine when one is lost | When stage 1 is in daily use |
| 3 | Batches, such as backtests, evaluations and data processing | Hundreds of tasks at once, each counted when it is done, the missing ones run again | When stage 2 is stable |
| 4 | Long tasks: training, and workspaces for AI agents | Programs that save their progress continue elsewhere; choosing machines by hardware such as a GPU | When there is a real need; designed separately |

Each stage is useful by itself and carries nothing that only a later one needs.

## Design

- [x] Choose the technology
- [x] Write the [architecture](architecture.md) and the [design of stage 1](design/README.md)
- [ ] Find out whether an existing command can be split into steps that run with only the files they declare

## Stage 1

- A small file in the project names the base image, the commands that install dependencies, and the lock files. The environment made from it is kept and used again until one of them changes. Without the file, tugg [recognizes](design/recognition.md) the environment.
- After a lost connection, the task goes on and its log is picked up where it stopped.
- A task goes to the worker that is done first, or to one with the labels it asks for. Memory and processors, known from earlier runs, decide what runs at the same time. Without room anywhere it waits, and says for what.
- The next run finds what the last one has left: the environment, downloads, and what tools remember.

Built in this order:

1. [x] The [engine boundary](design/engines.md) with its tests, Docker behind it, and the [runner](design/runner.md)
2. [x] One command from start to end
3. [x] Recovery, with connections cut and processes killed at random moments
4. [x] Several workers: labels, choosing, waiting, what they do at this moment
5. [x] Caches for what tools keep inside the project, and shared between projects
6. [x] Installing with one command
7. [x] Steps that need macOS, [in the sandbox of a Mac](design/macos.md)
8. [x] Steps that start containers themselves, [in virtual machines on a Mac](design/virtual-machines.md)
9. [x] More than [one environment](design/project-file.md#several-environments) in a project
10. [x] Steps that change macOS, [in machines with macOS](design/macos-machines.md)
11. [ ] Steps that start containers on Linux, with KVM
12. [x] A size limit for what is kept: files, logs and outputs on the coordinator, files and caches on a worker
13. [ ] A coordinator on a machine that stays on, used from the computers you work on

Done when:

- projects in daily use run their checks through tugg;
- repeated disconnects, killed processes and closed laptops, at random moments, have produced no false success;
- services that run on the same machines are not affected.

## Under discussion

- **Images for the containers of a step.** The Docker of a step is empty each time, so it fetches them each time. A cache that only reads from registries would spare that, and has to be weighed against finding what another step has left.
- **Images after a power cut.** Docker does not wait until the files of an image are on the disk. If the machine loses its power just then, some are empty afterwards, and Docker does not notice. In [a virtual machine](design/virtual-machines.md#when-it-is-cut-off), tugg deletes all images then. On any other worker, Docker belongs to the owner, so tugg would have to know which images it had made shortly before the machine started again.
- **Changes while a command runs.** A workspace that follows the project's files, for development servers and tests that watch files. Its answer would be about whatever the files were at each moment, so it cannot replace a task, whose result is about one state of the project. Mutagen, which keeps directories the same in both directions, leaves conflicts for a person to solve. It would be a mode of its own in stage 4.

## Asked of every stage

What stage 1 builds has to carry the later stages, so these hold from the start:

1. A task states what it needs (processor, memory, system, network), not where it runs.
2. Environment, task and result are separate, and each has an identity.
3. Tasks are kept by a machine that stays on, not by the computer that submitted them. When that machine is away, running tasks go on and hand in their results later.
4. Every attempt has a number, and one result is accepted.
5. The API comes first, and the command line uses it.
