# 0003: Docker, behind a boundary of our own

Status: accepted

## Context

Steps run in containers ([0001](0001-tasks-run-in-linux-containers.md)), and something has to run these. What does so today may not be the best choice later: other engines appear, and long tasks for AI agents may need stronger isolation.

What comparable products do, read in December 2026:

| Product | What runs its tasks |
|---|---|
| act, GitLab Runner, Nomad | The machine's Docker; GitLab Runner and Nomad also Podman |
| Dagger | An engine of its own, which Docker, Podman, nerdctl or Apple's `container` starts |
| BuildBuddy, self-hosted | A choice of OCI containers, Docker, Podman, Firecracker, a sandbox, or nothing |
| microsandbox, Fly.io Sprites | A small virtual machine for each task |
| SkyPilot | Kubernetes |

## Decision

tugg uses the Docker Engine API. All of it is in one package, behind [operations written from tugg's needs](../design/engines.md). The same tests decide for every engine whether it can be used.

## Rationale

- Docker's API is available on Linux, and on Macs through Docker Desktop, OrbStack and others. Podman offers it too.
- The operations are the part that runs, keeps and copies, which other engines have as well. What Docker alone offers stays out.
- The tests matter more than the list of operations. Two engines can offer the same operation and differ in what they report after a power cut, and tugg's answers depend on that.

## Alternatives

- **Docker's API used throughout:** less code now, and a rewrite later.
- **An engine of our own:** no engine to install, and we would maintain images, networks, and virtual machines on macOS.
- **Kubernetes:** offers queues, choosing machines and limits. It does not skip, make environments from lock files or send uncommitted changes. K3s, its small form, runs on Linux only, and documents a minimum of about 1.2 to 1.6 GB of memory for a server and 270 MB for an agent.
- **A small virtual machine for each task:** stronger isolation than one's own tests and builds need.

## Consequences

- One engine is written and supported in stage 1. The engine in memory, used by tests, keeps the boundary honest.
- A feature that only one engine has cannot be used unless the boundary gets an operation for it.
- Changing the engine makes environments again. Results are kept.
