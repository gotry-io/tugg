# Vision

tugg makes the machines you own work as one computer. You hand it a task. It finds a machine with room, prepares the environment, carries on after an interruption and splits the work where that is faster, until the task is done.

## For whom

People who own a few machines of different kinds, such as a laptop, a small desktop and a server, and the AI agents that work for them. These machines are not a data center: they are closed, restarted, taken along and used for other things, and nobody administers them.

## What to expect

These are targets. None has been measured yet.

| What you notice | When it is achieved |
|---|---|
| Another machine is more computing power | From nothing to the first task in 5 minutes, without setting up an environment by hand |
| Hand it over and forget it | The computer that submitted a task can be switched off. When the machine running it loses power, the task is still completed. There is never a false success |
| It does not matter where it runs | The same task gives the same result on another machine |
| It gets faster with use | The second run finds its environment and caches, and takes as long as it would where it always ran, plus 2 seconds. A task that can be split runs at least 1.6 times as fast on two equal machines, and 3 times on four |
| It stays out of the way | A machine's owner and its services come first. Without tasks, tugg uses almost no memory |
| People and AI agents use it alike | Everything the command line does, the API does. Why a task waits and why it failed can be read by a program |

## How it works, in one idea

A **step** is a command, the files it reads and the environment it runs in. It gives an exit code, a log and the files it writes.

The identity of a step is computed from those three inputs. Two steps with the same identity have the same result, and everything else follows from that:

- a step that was done is not done again;
- after an interruption, only the unfinished steps run;
- a step can run on any machine that fits, so steps can be shared out.

This is the model of Bazel's [remote execution API](https://github.com/bazelbuild/remote-apis). Bazel asks a project to describe its build in Bazel's own files. tugg takes the commands a project has.

## What it will not do

- Serve several users or tenants.
- Host services that stay online.
- Be a cloud, or need one.
- Split one large model across machines to run it.
- Move the memory of a running program to another machine.

## Comparable products

Read in December 2026, from their documentation and source.

| Product | What it does | What is missing for a few machines of one's own |
|---|---|---|
| HTCondor 26 | The closest. Uses idle machines, puts their owners first, finishes a job elsewhere when a machine fails, leaves programs unchanged | Made for research clusters with an administrator. We found no way to skip a job that was done before |
| SkyPilot | Recovers interrupted jobs; uses one's own machines and clouds together | One's own machines have to run a Debian-based system, and it sets up Kubernetes on them |
| Bazel with remote execution | Skips, splits and spreads work over many machines | The project has to be described in Bazel's files |
| Dagger 1.0 | Steps in containers, skipped by content | No scheduling across machines when self-hosted |
| Fly.io Sprites 2.0 | Environments that are saved, copied and moved | Cannot be self-hosted |

We found none that has all five of these: a few mixed machines that come and go, commands left as they are, environments prepared automatically, work not repeated, and self-hosted. This covers the products we looked at, not every product there is.
