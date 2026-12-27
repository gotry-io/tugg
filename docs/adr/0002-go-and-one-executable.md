# 0002: Go, SQLite, one executable

Status: accepted

## Context

tugg runs on macOS and Linux, spends most of its work directing a container engine, and keeps records that must survive a power cut. It should be easy to install and use almost no memory without tasks.

## Decision

One executable in Go, without cgo, for the command line and the coordinator. Records are in SQLite.

## Rationale

- Docker maintains client libraries for Go and Python. Those for other languages are made by others and not tested by Docker (Docker's SDK documentation, December 2026).
- Comparable tools are mostly in Go: Dagger, BuildKit, BuildBuddy, Buildbarn, Nomad, the Buildkite agent, GitLab Runner.
- Without cgo, one computer builds the executables for all systems.
- SQLite is one file and needs no server.

## Alternatives

- **Rust** (Turborepo, moon, NativeLink, microsandbox): uses less memory and rules out more mistakes when compiling. Only the coordinator stays in memory, on one machine, which makes the difference small. Its Docker library is not Docker's own.
- **TypeScript or Python:** need a runtime on every machine, or a large package.

## Consequences

- The coordinator's memory without tasks has to be measured once it exists. We expect tens of megabytes at most.
