# 0006: The network is available, and its use is watched

Status: accepted

## Context

A result can be [used again](../design/steps.md#skipping) when it depends only on what the step declares. What a step fetches from the network is not declared, and a step that reaches the network may change something there, so it should not be repeated without asking.

Cutting the network off would settle both. We ran the checks of four projects without it. No test that ran failed for want of it, but a tool did: a package manager looked up an index again before starting a test, in an environment where it had started another command without the network minutes before. A failure that comes and goes like this is hard to understand.

Comparable products differ. BuildBuddy's containers have no network by default, and Nix builds have none. Bazel's own sandbox allows it, and uses results again all the same.

## Decision

A step has the network unless its project turns it off. The [runner](../design/runner.md#watching-the-network) watches whether anything leaves the container.

- **Nothing left:** the result can be used again, and an interrupted step is repeated.
- **Something left:** the result stands for this run only, and an interrupted step is repeated only if it is declared `repeatable`.
- **Not known,** because the runner could not watch: treated as if something had left.

## Rationale

- A command that works on your computer works through tugg, without settings.
- What a step does is measured, not declared, so a wrong or forgotten setting cannot lead to a false result.
- tugg can say why a step was not skipped, with the names it asked for.

## Alternatives

- **No network unless declared:** strict and simple to build. The first attempt with many projects would fail.
- **Network, and results used again anyway,** as Bazel does: a test that depends on a web site would be reported as passed while the site is down.
- **Counting packets with the kernel's counters:** they count traffic inside the container differently from traffic that leaves, and gave wrong answers with large amounts of the former.

## Consequences

- A tool that asks the network every time keeps its step from being skipped. tugg names it, and the project can prepare the tool or set `network = false`.
- The runner needs the right to watch the network card. The step's command does not get it, except [in a virtual machine of its own](../design/virtual-machines.md#what-a-project-says), and then it counts as having used the network.
- A step can reach what the worker can reach, also in the owner's own network, as it could when run on that machine directly.
