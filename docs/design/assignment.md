# Assignment

Which command runs where, and when.

The aim is that the person waiting has the result as early as possible. A cluster scheduler often aims to fill machines, so that fewer are needed. Here the machines are few, different, used by their owners, and already paid for.

## Labels

A worker has a name, an architecture (`arm64`, `amd64`) and the labels its owner gives to it, which are plain words. A command can ask for any of them, in `tugg.toml` or with `--on`, and runs only on a worker that has all of them.

- If no worker has them, the task ends at once and names the workers and their labels. Waiting would be in vain.
- If one has them and is busy or away, the task waits for it.

## What is known

**About a command,** from its last five runs, which the [runner](runner.md) measures: how long it took, how many processors it kept busy, and its highest memory use. So does each install command of an environment.

**About a worker:**

| Known | From |
|---|---|
| Processors and memory its owner gives to tugg | `tugg worker add` |
| What tugg's own steps have there | The coordinator |
| What everything else uses there now | A look at the machine |
| How fast one processor is | A calculation by the runner when the worker is added |
| Which environments it has, and which commands ran there | The coordinator's records |

**tugg looks when it has something to run.** A task that comes has all workers looked at, at the same time, and waits up to 3 seconds for that; what was seen in the 5 seconds before counts too. For a machine that takes longer to answer, what was seen in the last 30 seconds counts, or it is left out until it answers. As long as a task waits for room, tugg looks every 5 seconds, because nobody tells it when other programs end. Otherwise it looks only for `tugg status`.

A look costs a line of text over the connection that is there anyway, and half a second: how idle processors are is the difference between two readings. On Linux it tells how much memory is available too. On a Mac it does not, because containers there have a virtual machine with memory of its own. Measured in December 2026 over SSH: 0.55 seconds for a laptop, 0.7 for a network storage device.

## Choosing a machine

**Leave out** the workers without the labels, those that give less memory than the command needs while another one gives enough, those that do not answer, and those that could not get the image of the environment in the last 10 minutes while another one may.

**Estimate** for each of the others when the command would be done:

```
done = wait + prepare + run

wait     until steps before it have ended there, and enough memory and processors are free
prepare  the install commands of the environment that this worker lacks
run      what it took there before
```

- If the command never ran on this worker, its longest run elsewhere counts, since the caches are empty here. It is converted by the speed of one processor, and by the number of processors if the step kept more of them busy than there are here.
- If it never ran anywhere, 5 minutes on the strongest worker are assumed, and 1 minute for an install command.
- If other programs keep processors busy that the step would use, it is assumed to take that much longer, up to four times.

**Take the earliest.** If that is a worker without room at the moment, the task waits for it, and later ones can use the rest. Two exceptions: nobody waits for a worker because of an assumed 5 minutes when another one can start now, and estimates closer than a tenth count as equal. Then the one that can start now wins, then the one on which the command ran before, then the one with more free memory.

**Decide late.** As long as a task waits, it belongs to no worker. The choice is made again when a step ends, a worker is added, removed or answers again, and with every look.

**Look again before it begins.** When the environment took longer than 5 seconds to make, the machine is looked at once more. If other programs have taken the memory that the command needs, the choice is made again, and the environment stays for the next time. Processors that are busy by now only make it slower.

**First come, first served.** What a task that came earlier is waiting for is not given to a later one.

**If there is no room anywhere, the task waits,** however long that takes. It says for what, and so does `tugg status`.

## Other programs come first

A step does not start where other programs leave less than a quarter of the processors it can use, or less memory than it needs. It waits, or runs elsewhere. After 10 minutes, busy processors alone do not keep it waiting any longer, since it would only be slower. Without memory it would harm the others, so for that it waits on.

A step that runs has a quarter of the usual claim on the processors, so other programs get theirs first. It is not stopped when the machine becomes busy.

## Side by side on one machine

One worker runs several steps at once when they fit. There is no fixed number of steps, because ten short checks can fit where two test suites do not. Three limits hold together:

| Limit | Set by | When it is reached |
|---|---|---|
| Memory for all steps | The owner, per worker | The next step waits. It is never exceeded |
| Processors for all steps | The owner, per worker | The next step waits |
| Number of steps | 16 | The next step waits. It guards against a flood of tiny ones |

`tugg worker add` takes three quarters of the memory and all processors but one, counted from what the container engine has, unless `--memory` and `--cpus` say something else. Where the owner's programs leave less than that, it takes nine tenths of the memory that is available.

What these parts weigh, measured with the checks of a Go project of 3,658 files on a laptop with 8 processors:

| Compiler cache | Processors | Duration | Processor time | Busy on average |
|---|---|---|---|---|
| Empty | 8 | 24 s | 122 s | 5.1 |
| Empty | 4 | 36 s | 130 s | 3.6 |
| Empty | 2 | 52 s | 97 s | 1.9 |
| Empty, two such steps at once | 8, shared | 58 and 58 s | 174 and 173 s | 3.0 and 3.0 |
| Warm, one file changed | 8 | 2 s | 4 s | 2.5 |

- The compiler cache matters most: 30 times the work.
- Half the processors made it 1.5 times as long, not twice.
- Two steps that each keep most processors busy were done after 58 seconds side by side. One after the other takes 48.

- **Memory** set aside for a step is the highest use measured, plus a fifth. The first run on each worker gets all of it, since the caches are empty there: filling them can take several times as much as using them. If a step exceeds a measured amount, it runs again with more. If it exceeds the limit its project declares, it has failed.
- **Processors** set aside for a step are those it kept busy in earlier runs. One that waits for a clock or a server hardly counts.
- **Idle processors are used.** A step also gets those that nobody has when it starts, unless `cpus` limits it. A later step gets them as well, and then both use them.
- **Inside a step** there is often more: a test runner starts as many processes as it sees processors. A step therefore sees only the processors it was given. With Docker this takes a set of processors; a limit on processor time leaves tools seeing all of them.
- **A small step does not pass** a large one that waits for the same worker, so a large one is not kept waiting for good.

## Limits of one step

Every step has limits, set or not, so that a mistake in one cannot take the machine from its owner or from other steps.

| Limit | Without a setting | When it is reached |
|---|---|---|
| Memory | The amount set aside for it; the first run on a worker: all it offers | Ended, and run again with all the worker offers. If it had used the network, it is not repeated: tugg says so and ends with 125, because the amount was its own guess. With `memory` set, or when it had all there is, it has failed |
| Processors | Those it was given | It gets slower |
| Time | 1 hour | Failed |
| Processes | 4,096 | Starting another one fails inside the step |
| Disk | Until 5 GB are left free on the worker | The runner ends the step; failed |
| Log | 64 MB | The middle is left out |

The disk is watched by the runner because Docker can limit the size of a single container only on some file systems.

## Several machines for one task

A task runs on one worker. It moves to another one in two cases:

- The worker cannot get the image of the environment, because its registry does not answer from there. The command has not begun, so nothing is lost.
- Its owner says that the worker will not answer again ([attempts.md](attempts.md#a-worker-that-does-not-answer)).

Splitting a command, so that its parts run on several machines, comes with [steps](../roadmap.md): a machine takes the next part when it has finished one, so a fast one does more, and the part of a machine that disappears goes back to the queue. How a test command is cut depends on the test tool and is designed separately.

## When an estimate is wrong

It costs time and nothing else: whether a step succeeded does not depend on where it ran.

## Checked by simulation

This was done before it was built, with a model of it. Four hours of tasks from four projects, on three machines (8, 10 and 4 processors, relative speed 0.85, 1 and 0.5, memory allowances of 12, 5 and 14 GB) whose owners also use them at times. 24 random runs, 2,108 tasks for each way of choosing; estimates were off by up to 30 percent.

| Way of choosing | Mean time until a task is done, empty compiler cache costs 5 times the work | The same, 30 times |
|---|---|---|
| The first machine with enough memory | 307 s | 281 s |
| Queue, preparation and earlier duration only | 276 s | 257 s |
| As described here | 222 s | 212 s |

It is a model with assumed machines and loads, not a measurement of tugg. It says which way of choosing is better, not by how much in a real house.

## Comparable products

Read in December 2026, from documentation and source.

| Product | How it chooses |
|---|---|
| icecream | Work done per processor second, reduced by current load and running jobs. Prefers machines that have the compiler environment, and tries machines it knows nothing about |
| Dask | Where a task can start soonest: queue plus transfer of its data |
| BuildBuddy | Prefers machines that ran similar work. Sizes tasks from measured use when that is enabled, and raises the size after running out of memory |
| HTCondor | Matches requirements, ranks by preference, and its desktop policy suspends jobs when the owner returns |
| GNU parallel | Looks at the load and the free memory of a machine before it starts a job there, if asked to |
| Sparrow | Asks a few machines when a task comes, and gives it to the first one that has room |
| Kubernetes, Nomad | Leave out, then score. Kubernetes can favor nodes that have the image; Nomad's score is mainly about filling machines |

tugg looks when a task comes, like GNU parallel and Sparrow. icecream and HTCondor have a program on each machine that reports at intervals, and tugg installs none. It takes the measured speed from icecream, the time for preparation from Dask, the sizes from BuildBuddy and the owner's precedence from HTCondor. It puts them into one estimate of when a step is finished, because a person is waiting for that.

Labels, in the same products and in those that run checks:

| Product | How a job names machines | If none fits |
|---|---|---|
| GitHub Actions, own runners | `runs-on`: labels, all of which a runner needs. Each has its system and architecture by itself | It waits, up to a day |
| GitLab Runner | `tags`: words, all of which a runner needs. The documentation advises to tag runners that share a cache | It is stuck until one is added |
| Buildkite | `agents`: keys with values, all of which an agent needs | It waits |
| Nomad | Constraints have to hold; affinities are wishes with a weight | It waits, and the reason is shown |

tugg has words that all have to fit. Wishes with weights are left out: which machine is better is estimated, and a person would have to tune them. A label that no worker has is most often a typing mistake, so the task ends and says so.
