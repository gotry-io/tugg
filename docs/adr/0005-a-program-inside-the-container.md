# 0005: A small program of ours inside the container

Status: accepted

## Context

A worker has nothing of tugg installed ([0004](0004-nothing-installed-on-workers.md)). With only an engine there, every file has to be sent for each step, nobody enforces time limits while the coordinator is away, and whether a step ran to its end has to be read from the engine's exit code. That code can be 0 for a step that was stopped half way.

## Decision

tugg puts a small program, the [runner](../design/runner.md), into the containers it starts. It receives missing files, starts the command, enforces the time limit and writes a record of the ending. A step without that record has not run to its end.

## Rationale

- The record comes from a program that watched the command. It means the same with every engine.
- The engine needs fewer abilities: running a container with volumes, and talking to one. Copying files, time limits and the meaning of exit codes move into tugg. That makes an engine easier to replace.
- Only changed files travel.
- Tekton, Argo Workflows, Dagger and GitLab Runner do the same or part of it.

## Alternatives

- **An image of our own as the base of every step:** projects need their own images, and we would have to maintain one for every language and version.
- **A helper container only, as in GitLab Runner:** moves files, but does not see how the command ends.
- **The engine alone:** no program to build and hand over. It works with Docker when containers are ended by force, but each engine would need its own proof.

## Consequences

- The coordinator's executable grows by the runner for two architectures, about 6 MB before compression.
- The runner is a Linux program. A future engine that runs something other than Linux needs a runner of its own.
- The runner's version is part of the tests every engine has to pass, not of a step's identity.
