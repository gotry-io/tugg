# 0010: The owner writes the limits of a machine into a file

Status: accepted

## Context

There are two kinds of settings. What a command needs belongs to its project, is in `tugg.toml`, and comes with each command. How much of a machine tugg may use belongs to the machine's owner. It cannot come with a command: all projects share the machine, and two commands could say different things.

Adding a worker is something that is done once: tugg connects, measures, and perhaps makes accounts. A limit is something that is true from now on, and that its owner may want to change at any moment, also while commands run.

## Decision

The limits and labels of all workers are in one file on the coordinator's computer, `~/.tugg/config.toml`. The coordinator reads it with every command, and every two seconds for what waits or runs. `tugg worker add` has no options for them.

What the file says is applied as a whole or not at all. As long as it is wrong, new commands are refused.

## Rationale

- One place shows what the owner has said, and a line that is deleted is back to the usual.
- A change needs no command, no new connection and no pause.
- GitLab Runner does the same: a machine is registered once, and the limits are in `config.toml`, which is read again every 3 seconds. HTCondor keeps them in files, too, and `condor_reconfig` has them read. (Documentation of December 2026.)
- Going on with limits that the owner did not mean could take memory from services on the machine. A command that is refused does no harm, and says what is wrong.

## Alternatives

- **Options of `tugg worker add`, given again to change something:** nobody expects that adding changes something, and it looks at the machine and measures it each time.
- **A command that changes one setting,** like `docker node update`: checked at once. But what was said is visible only through another command, and the way back to the usual needs a word of its own.
- **A file on each worker:** the owner of a machine would say it there. tugg places nothing of the kind on workers ([ADR 0004](0004-nothing-installed-on-workers.md)), and the workers of one user would have their settings in several places.

## Consequences

- The coordinator changes limits while steps run ([what happens to them](../design/assignment.md#memory-is-lent)).
- It records what the file said last, so that a coordinator that starts while the file is wrong has limits to go by.
- `--macos` stays an option of `tugg worker add`, because making accounts needs an administrator's password on that Mac.
