# 0007: Environments from the project's files, on images of others

Status: accepted

## Context

Before its first task, a project needed a `tugg.toml` with an image and the commands that install its tools. What these say is already in the project: `go.mod` names Go's version, a lock file names the packages.

Some of the projects we use tugg for need several languages at once, such as a service in Python or Rust with a web page. No official image has more than one.

## Decision

Without an image in `tugg.toml`, tugg [recognizes the environment](../design/recognition.md) from the project's files and runs the command. `tugg init` writes it down.

It uses images that others publish: the official one of a language, and mise's where there are several. tugg publishes none.

An image can also come from a registry that asks for a login. There is no support for a Dockerfile.

## Rationale

- The first task needs no preparation, and the project's own files stay the only source for versions.
- An image has to be made again for each security fix, for each architecture, for as long as somebody uses it. The official ones are, and registries near the worker have copies of them.
- mise installs prebuilt Go, Node.js and Python in the versions the project names. It has the MIT license, and is what Railpack uses for the same purpose.
- Building a Dockerfile needs a builder, which [engines](0003-an-engine-boundary-of-our-own.md) do not have in common. An image that was built elsewhere works with all of them.

## Alternatives

- **Only `tugg init`:** the file would repeat what others say, and be wrong after the next upgrade of Go.
- **Images of our own with all languages:** large, and a duty that does not end.
- **mise for one language too:** one way instead of two. Official images are fetched once for all projects, and more registries have copies.
- **An environment for each directory:** smaller ones. But a command in the top directory, such as `make check`, needs all of them.

## Consequences

- A project's environment changes when these files change, without anybody touching `tugg.toml`. tugg names it before each task.
- New languages, lock files and usual versions come with new versions of tugg. A new usual version changes environments that name none.
- What tugg does not recognize still needs a `tugg.toml`.
