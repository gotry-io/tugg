# 0008: Virtual machines for what containers cannot do

Status: proposed

## Context

Two kinds of commands can run neither in a task's container nor in [the sandbox on a Mac](0009-macos-commands-run-in-the-systems-sandbox.md):

- tests that start containers themselves, such as those of tugg, since a task never gets the engine's socket;
- tests that change macOS: they need `root`, set routes, install a service or try an installer.

Without a way for them, people keep a second tool, which knows nothing of what tugg runs on the same machine.

## Decision

A step can have a virtual machine of its own, on a Mac with Apple silicon. It is a copy of a saved one, gets a fixed amount of memory, and is deleted afterwards. tugg drives [Tart](https://github.com/openai/tart) for this, which the owner installs as they install Docker.

- A project whose commands start containers says `containers = true`. Its steps run in containers as always, inside a Linux machine with a Docker of its own.
- A project whose commands change macOS says `system = "macos"` and names the `image` of a machine.

All other steps run without one.

## Rationale

- Everything the container promises still holds: the same environment everywhere, nothing left over, a memory limit, no files of the owner.
- One addition closes both gaps.
- Copies share their disk with the original until they write, so making one costs neither time nor space.
- The Docker in a step's own machine holds nothing of the owner. So the step can have its socket, and the owner's engine stays closed.

## Alternatives

- **Docker inside a container:** needs a container with all rights, which can take over the machine that the owner's containers share. GitLab documents this for its runners.
- **Handing over the engine's socket:** the same, more directly.
- **Lume** instead of Tart: MIT license, similar operations. It reports its use to its makers unless that is turned off.
- **Apple's Virtualization framework, used by a program of ours:** needs a signed program on the worker ([ADR 0004](0004-nothing-installed-on-workers.md)), and means building again what Tart has.

## Consequences

- Hard rule 4 allows a virtual machine beside a container.
- tugg gets a second engine, and a worker can have two.
- A machine keeps its memory from start to end. Apple allows two with macOS at a time on one Mac.
- An image with macOS takes about 35 GB on the worker, one with Xcode 94 GB. What needs only Xcode runs in the sandbox instead.
- macOS uses the network by itself, so it is not known whether a step did. Such a step counts as having used it.
- Tart's license, FSL 1.1, allows using it and forbids competing products. It becomes Apache-2.0 after two years. tugg does not contain or distribute it.
