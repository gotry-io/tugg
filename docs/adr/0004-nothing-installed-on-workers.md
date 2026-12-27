# 0004: Nothing of tugg is installed on workers

Status: accepted

## Context

A worker is a machine that someone uses for other things. Comparable tools place a program there: HTCondor, the Buildkite agent and errand run a service on every worker. A service has to be installed, updated together with the others, and secured.

## Decision

A worker needs an SSH server and a container engine. The coordinator reaches the engine's socket over SSH and does everything through it. What tugg places on a worker is inside the engine and carries a label.

## Rationale

- Adding a worker is naming it. Versions cannot differ between machines.
- The engine already does what a service would: it keeps a container running without a connection, keeps its log and remembers how it ended.
- Without tasks, nothing of tugg runs on a worker.
- No new port is opened, and access is what SSH already grants.

Tested with two computers in one house: connecting took 0.3 seconds, and after the connection was cut in the middle of a step, the log was complete and the exit code right.

## Alternatives

- **A service on each worker:** enforces time limits and receives only changed files. A [program inside the containers](0005-a-program-inside-the-container.md) does both.
- **A program sent over SSH when needed:** the same advantages, and a build for each system and processor to send.

## Consequences

- An engine without a connection for its operations cannot be used this way.
