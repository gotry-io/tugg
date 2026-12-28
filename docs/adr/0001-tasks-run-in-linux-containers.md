# 0001: Tasks run in Linux containers

Status: accepted

## Context

A task has to give the same result on every machine. The machines differ: macOS and Linux, different versions, different tools installed. Commands that run directly on them read those differences.

## Decision

Every task runs in a Linux container that is made for it and removed afterwards. tugg itself runs on macOS and Linux; on macOS, the containers run in the virtual machine of the container engine.

A container starts from a saved environment, made from the project's base image, install commands and lock files. The environment is a cache: it can be deleted and made again.

## Rationale

- Tools, libraries, paths and the system are the same everywhere, so a result can be used again on another machine.
- Nothing is left over from the task before.
- A container has a memory limit, and does not see its owner's files.
- An undeclared file is absent, so a task fails instead of using an old result.

Comparable products, read in December 2026:

| Product | Linux tasks | macOS tasks |
|---|---|---|
| Dagger 1.0 | Containers | None |
| BuildBuddy | Containers by default | On Macs the user provides, optionally without isolation |
| Buildkite hosted agents | An environment per job, removed afterwards | A macOS virtual machine per job, removed afterwards |
| GitLab Runner | Docker | A shell executor, which does not promise a clean environment |

They use containers where they can. Running outside one exists for building and testing Apple software.

## Alternatives

- **Directly on the machine:** faster on a Mac, but the result depends on the machine, and what one task leaves behind reaches the next.
- **A virtual machine per task:** stronger isolation, more memory and time per task. The tasks are the user's own code, so the isolation of a container is enough.

## Consequences

- Commands that need macOS take another way: [the system's sandbox](0009-macos-commands-run-in-the-systems-sandbox.md) or [a virtual machine](0008-virtual-machines-for-what-containers-cannot-do.md).
- A worker needs a container engine.
- On a Mac, a task in a container can be slower than the same command run directly.
- Containers are discarded, so compiler caches are kept outside them. A result must not depend on such a cache: with an empty one, it is the same.
