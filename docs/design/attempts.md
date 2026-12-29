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
| An attempt that is begun, no container or one that was never started, and nothing in its volume says that the runner has begun | Stopped in the middle of 3 | Continue at 2, with the same attempt. The engine may be starting it at this moment, which does no harm: in one volume, the runner begins once |
| An attempt that is begun, no container, and its volume without a record | The worker lost it | Interrupted. The volume says whether the command had started and used the network; if the volume is gone as well, the network counts as used |
| The same, and the volume has a record | Somebody removed the container after its end, or its [virtual machine](virtual-machines.md#when-it-is-cut-off) was cut off then | Continue at 5, and say that the end of the log can be missing |
| A running container | The coordinator was away | Follow it |
| An ended container without a result | Stopped between 4 and 6 | Continue at 5 |
| A container whose result is recorded | Stopped between 6 and 7 | Remove it |
| A container of an earlier attempt, or of a task that is over | It woke up late, or the coordinator was killed before it had removed it | Remove it, never read its result |

**What was under way comes to its end first, and waits for no other task.** It has its memory from before the restart, and another task can need that to make an environment. If the environment of an attempt is gone, the attempt counts as interrupted and gives its memory back before the environment is made again.

The same is true when only the connection breaks. The engine may have begun the attempt before that, so when it says at the second time that the environment is missing, the attempt is looked at like one that was found. The environment is made and the step run again only when the container is gone and its volume says that the runner has not begun.

When a task ends, its attempts without a result are closed in the same transaction. So a container on a worker belongs to an open attempt of an open task, or it is removed at the next connection.

## Requests that are lost

The command line can ask at the moment in which the coordinator is killed.

- **A task.** Whether it was recorded cannot be known without an answer. The command line gives every request a random key and sends it again when the coordinator is back. The same key makes no second task. If no coordinator answers from the beginning, the command line says so and does not wait.
- **Canceling** is recorded before it is answered. The next coordinator ends the task, whether or not the worker answers.
- **Outputs** are asked for again until they have arrived.
- **The connection to a worker** ends together with the coordinator, however that ends: `ssh` runs a small loop on the worker, whose input the system closes. (With `ssh -N`, it stays for good.) Each line sent to the loop makes it say how busy the machine is.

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

A closed laptop does not end its containers. They stand still and go on when it is opened. Not answering is therefore not an interruption: the attempt stays, the task says that the worker does not answer, and the coordinator keeps trying. A task that has not begun there takes another worker.

- **What the task says** is what `ssh` or the engine reported, and since when. Every step of the order above can be repeated, so the coordinator simply goes on when the worker answers again.
- **Gone for good.** That is for the owner to say, with `tugg worker remove <name> --lost`. In the same transaction in which the worker is forgotten, its attempts without a result are closed as lost: those that were not begun have done nothing, and of the others it is not known whether they used the network. So a repeatable step goes to another worker, and any other ends its task as interrupted.
- **Away or busy.** A very busy machine can take so long to accept an SSH connection that it seems to be gone. It is asked for up to 45 seconds each time.
- **Time limits** count the time a step runs, so a closed laptop should not use them up. The runner enforces them, so they hold while the coordinator is away. Whether the runner's clock stands still while a laptop is closed has to be tested.

## Queue

A step starts when the memory and processors it needs are free within what the worker's owner gives to tugg. How much it needs is known from earlier runs. Memory that nobody needs is lent. The order, and how steps share a machine, are described in [assignment.md](assignment.md#side-by-side-on-one-machine). A worker can be set to take tasks only while it is on mains power.

## What is kept

Records, logs and output files have a common size limit; the ones unused for longest go first, and a result goes together with its files. When the [limit of a log](assignment.md#limits-of-one-step) is reached, the log says what is left out.

## Tested at random

`TestAtRandom` in `cmd/tugg` gives commands as several people would, while harm is done at random moments: connections cut, the coordinator killed or stopped, the worker away or restarted, containers killed, stopped, paused or removed, with their volume or without, environments removed. Then it compares what each person saw with what the commands noted about themselves:

- a success or a failure only for a command that came to its end, with its own exit code, the whole log and the right output;
- no command run twice that was not harmed, and none that had used the network;
- interrupted only what was harmed, canceled only what somebody canceled, and nothing else;
- every task ends, and no container, volume or connection is left behind.

`make check` does this for 15 seconds, `make random` for five minutes. A closed laptop is imitated by pausing a container, which stops the runner as well, but not the clock of the machine.
