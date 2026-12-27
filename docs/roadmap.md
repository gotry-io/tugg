# Roadmap

Current stage: **1, being built**. There is nothing to use yet.

| Stage | Tasks | What it adds | Begins |
|---|---|---|---|
| 1 | Tests and builds, one worker | One environment everywhere, skipping what has not changed, a queue, reconnecting | Now |
| 2 | Tests and builds, several workers | [Choosing a machine](design/assignment.md), splitting a task, moving to another machine when one is lost | With a second worker that has enough memory |
| 3 | Batches, such as backtests, evaluations and data processing | Hundreds of tasks at once, each counted when it is done, the missing ones run again | When stage 2 is stable |
| 4 | Long tasks: training, and workspaces for AI agents | Programs that save their progress continue elsewhere; choosing machines by hardware such as a GPU | When there is a real need; designed separately |

Each stage is useful by itself and carries nothing that only a later one needs.

## Design

- [x] Choose the technology
- [x] Write the [architecture](architecture.md) and the [design of stage 1](design/README.md)
- [ ] Find out whether an existing command can be split into steps that run with only the files they declare

## Stage 1

- A small file in the project names the base image, the commands that install dependencies, and the lock files. The environment made from it is kept and used again until one of them changes.
- A command, or a step with declared inputs, is skipped when nothing changed. The answer says which earlier run the result comes from.
- After a lost connection, the task goes on and its log is picked up where it stopped.
- Each worker has a queue. Memory and processors, known from earlier runs, decide what runs at the same time. A busy worker and an absent one are told apart, and a task waits instead of silently running somewhere else.

Built in this order:

1. [x] The [engine boundary](design/engines.md) with its tests, Docker behind it, and the [runner](design/runner.md)
2. [x] One command from start to end
3. [x] Recovery, with connections cut and processes killed at random moments
4. [ ] Skipping whole commands
5. [ ] Steps
6. [ ] A size limit for what is kept: files, logs and outputs on the coordinator, files and compiler caches on a worker

Done when:

- projects in daily use run their checks through tugg;
- repeated disconnects, killed processes and closed laptops, at random moments, have produced no false success;
- services that run on the same machines are not affected.

## Asked of every stage

What stage 1 builds has to carry the later stages, so these hold from the start:

1. A task states what it needs (processor, memory, system, network), not where it runs.
2. Environment, task and result are separate, and each has an identity.
3. Tasks are kept by a machine that stays on, not by the computer that submitted them. When that machine is away, running tasks go on and hand in their results later.
4. Every attempt has a number, and one result is accepted.
5. The API comes first, and the command line uses it.
