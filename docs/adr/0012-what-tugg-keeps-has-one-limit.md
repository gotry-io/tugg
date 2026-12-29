# 0012: What tugg keeps has one limit for each machine

Status: accepted

## Context

Environments, caches, images, files and the disks of virtual machines make the next run fast, and they grow with each project. The machines belong to their owner and do other work. A full disk harms all of it, and tugg's own steps too. Nobody looks after such things regularly.

## Decision

tugg deletes by itself, and asks nobody. On each machine, everything it keeps has one limit: a fifth of the disk, at most 100 GB, or what the owner says. Whatever that limit, a part of the disk stays free. What was unused for longest goes first, and nothing that a step uses goes. The coordinator's computer has a limit of its own for files, outputs, logs and records. Details are in [keeping.md](../design/keeping.md).

## Rationale

- All of it can be made again, except old outputs, logs and records. So deleting too much costs time, and deleting too little can harm the owner.
- A limit that follows the size of the disk suits a small computer and a large server without a setting.
- One limit for all kinds is what an owner can judge: a disk has room or not. How it is divided shows itself by what is used.

## Alternatives

- **A command that cleans up:** Docker has `docker system prune`. It is given when the disk is already full, and then deletes what is needed next as well.
- **A limit for each kind of thing,** such as 30 environments: says nothing about space, and has to be set anew with each kind that is added.
- **Only an age:** simple, but in a busy week the disk fills up all the same. It is there besides.
- **A part that tugg may always have,** as BuildKit has: steps would stay fast on a full disk, at the cost of its owner.

## Consequences

- An engine says how much each thing takes, without what it shares with others (`Weigh`).
- Outputs and logs of old tasks go at some time. Who needs them for longer has to fetch them.
- A machine is looked at while a step runs there. One that nobody uses keeps what it has.
