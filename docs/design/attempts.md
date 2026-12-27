# Attempts

Running a step once is an attempt. Attempts of a step are numbered, and only the result of the latest is accepted.

## Order of work

1. Record the attempt as prepared.
2. Send the files the worker lacks.
3. Record it as begun, then begin it on the worker, under a name made from its number. The engine refuses a second one of that name.
4. Follow the log and write it down.
5. When the container has ended, fetch the runner's [record of the ending](runner.md#the-ending) and the outputs, and store them under their checksums.
6. Record the result in one transaction. This is the moment the step is done.
7. Remove the container.

If the coordinator stops at any point, it compares its records with what the worker has when it starts again:

| Found | Meaning | Then |
|---|---|---|
| An attempt that is prepared | Stopped between 1 and 3; the engine was not asked to start it | Continue at 2, with the same attempt |
| An attempt that is begun, no container, and its volume without a record | The worker lost it, or stopped in the middle of 3 | Interrupted. The volume says whether the command had started and used the network; if the volume is gone as well, the network counts as used |
| A running container | The coordinator was away | Follow it |
| An ended container without a result | Stopped between 4 and 6 | Continue at 5 |
| A container whose result is recorded | Stopped between 6 and 7 | Remove it |
| A container of an earlier attempt | It woke up late | Remove it, never read its result |

## How an attempt ends

| Ending | When |
|---|---|
| Succeeded | The runner's record says exit code 0, no limit reached, and every declared output present |
| Failed | The record says anything else; the reason is named |
| Canceled | You ended it |
| Interrupted | The container has ended and there is no record |

The engine's exit code decides nothing. Tested with Docker 29, it can be 0 in two cases that are no success:

- **Stopped half way.** When an engine shuts down, it asks each container to stop. A program that answers by leaving properly ends with 0, and the engine keeps that code.
- **Out of memory.** When the limit ends a child process and its parent carries on, the exit code can be 0. The kernel's count in the record shows it.

## After an interruption

A step that had not used the network is run again, as a new attempt, at most twice. One that had may have acted on something outside. It is run again only if it is declared `repeatable`; otherwise the task ends as interrupted and says what is not known. The runner's [note of the first packet](runner.md#watching-the-network) tells them apart; if it could not watch, the step counts as having used the network.

Steps that were done stay done.

## A worker that does not answer

A closed laptop does not end its containers. They stand still and go on when it is opened. Not answering is therefore not an interruption: the attempt stays, the task says since when the worker has not answered, and the coordinator keeps trying. In stage 1, with one worker, there is nowhere else to go.

- **What the task says** is what `ssh` or the engine reported, and since when. Every step of the order above can be repeated, so the coordinator simply goes on when the worker answers again.
- **Away or busy.** A very busy machine can take so long to accept an SSH connection that it seems to be gone. It is asked for up to 45 seconds each time.
- **Time limits** count the time a step runs, so a closed laptop should not use them up. The runner enforces them, so they hold while the coordinator is away. Whether the runner's clock stands still while a laptop is closed has to be tested.

## Queue

A step starts when the memory and processors it needs are free within what the worker's owner gives to tugg. How much it needs is known from earlier runs. The order, and how steps share a machine, are described in [assignment.md](assignment.md#side-by-side-on-one-machine). A worker can be set to take tasks only while it is on mains power.

## What is kept

Records, logs and output files have a common size limit; the ones unused for longest go first, and a result goes together with its files. When the [limit of a log](assignment.md#limits-of-one-step) is reached, the log says what is left out.
