# Assignment

Which step runs where, and when. Choosing between machines belongs to stage 2. What it needs to know is collected from stage 1 on, and the part about running steps side by side applies to one worker as well.

The aim is that the person waiting has the result as early as possible. A cluster scheduler often aims to fill machines, so that fewer are needed. Here the machines are few, different, used by their owners, and already paid for.

## First, avoid running

1. A step that has a [result](steps.md#skipping) needs no machine.
2. A step that is running already, for another task, is not started again. Both tasks get its result.

## What is known

**About a step**, from its last runs. The [runner](runner.md) measures this for every attempt:

| Measured | Used for |
|---|---|
| Processor time, and how many processors were busy | How long it takes on a given machine; whether it can share one |
| Highest memory use | How much memory to set aside |
| Time with a warm and with an empty compiler cache | What a machine with a warm cache is worth |
| Size of files, environment and outputs | Time for sending |

**About a machine:**

| Known | From |
|---|---|
| Processors and memory its owner gives to tugg | The worker's settings |
| What tugg's own steps use there | The steps running |
| What everything else uses there now | Asked before each decision |
| How fast it is now | A short calculation by the runner before each decision |
| How fast it is compared with the others | The same step's processor time on both |
| What it has: images, environments, files, compiler caches | The coordinator's records |
| How fast its connection is | Earlier transfers |

Speed is measured at the moment it is needed because a model name says little. A laptop that was busy with other work ran the same calculation at a quarter of the speed of an idle desktop.

## Choosing a machine

**Leave out** the machines that cannot run the step: another processor architecture, less memory than it needs, not answering, or on battery when the owner has excluded that.

**Estimate** for each of the others when the step would be finished:

```
finished = wait + prepare + run

wait     until enough memory and processors are free there
prepare  sending missing files + making or fetching a missing environment
run      processor time ÷ (speed now × processors the step can really get)
```

- The processors it can get are the smaller of what the step can use and what is left by the owner and by other steps.
- The processor time is the one measured with a warm compiler cache if the machine has one, and with an empty one if not.
- Everything is in seconds. Caches, distance and load need no weights that someone has to tune.

**Take the earliest.** If that is a machine without room at the moment, the step waits for it, and other steps can use the rest. Estimates closer than a tenth count as equal; then the machine with the warm cache wins, then the one with more free memory.

**Decide late.** A step belongs to a machine only once it starts. Until then it is in one common queue, and the choice is made again when a step ends, a machine appears or disappears, or its load changes.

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
- Processor time is steadier than duration, but not constant: 97 to 130 seconds alone, 174 when shared. The estimate starts from it and is corrected by what happened.

## Side by side on one machine

One worker runs several steps at once when they fit. There is no fixed number of steps, because ten short checks can fit where two test suites do not. Three limits hold together:

| Limit | Set by | When it is reached |
|---|---|---|
| Memory for all steps | The owner, per worker | The next step waits. It is never exceeded |
| Processors for all steps | The owner, per worker | The next step waits |
| Number of steps | 16, unless the owner sets another | The next step waits. It guards against a flood of tiny ones |

`tugg worker add` proposes three quarters of the memory and all processors but one, counted from what the container engine has, and shows both.

- **Memory** set aside for a step is the highest use measured, plus a fifth. A step without a measurement runs alone the first time. If a step exceeds a measured amount, it runs again with more. If it exceeds the limit its project declares, it has failed.
- **Processors** counted for a step are those it kept busy in earlier runs. One that waits for a clock or a server hardly counts.
- **Inside a step** there is often more: a test runner starts as many processes as it sees processors. A step therefore sees only the processors it was given. With Docker this takes a set of processors; a limit on processor time leaves tools seeing all of them.
- **A small step may pass** a large one that waits, but only while the large one would not start later because of it.
- **The owner comes first.** When other programs need the machine, tugg starts nothing new there. Steps that run go on with a lower claim on the processors.

## Limits of one step

Every step has limits, set or not, so that a mistake in one cannot take the machine from its owner or from other steps.

| Limit | Without a setting | When it is reached |
|---|---|---|
| Memory | The amount set aside for it; the first run: all the worker offers | Ended. Run again with more, up to what the worker offers. With `memory` set, or after using the network, it has failed instead |
| Processors | Those it was given | It gets slower |
| Time | 1 hour | Failed |
| Processes | 4,096 | Starting another one fails inside the step |
| Disk | Until 5 GB are left free on the worker | The runner ends the step; failed |
| Log | 64 MB | The middle is left out |

The disk is watched by the runner because Docker can limit the size of a single container only on some file systems.

## Order in the queue

1. Tasks someone is waiting for, before others.
2. Within a task, steps that others need, then short ones, so that a formatting mistake shows after seconds.
3. Otherwise first come, first served. Waiting raises a step's place, so that none waits forever.

## Caches and machines

| Kind | Where it is | Effect on the choice |
|---|---|---|
| Results | Coordinator | No machine is needed |
| Files | Store on each worker | Only missing ones are sent; usually small |
| Environments | Each worker | Made there, or fetched from another worker, whichever is estimated to be faster |
| Compiler caches | Each worker | Not moved. Work returns to the machine that has it, unless waiting for it costs more |

When a lock file changes, idle workers can make the new environment in advance.

## Splitting one step over several machines

The step is cut into many small parts, more than there are machines. Known long parts come first. A machine takes the next part when it has finished one, so a fast one does more, and the part of a machine that disappears goes back to the queue. How a test command is cut depends on the test tool and is designed separately.

## When an estimate is wrong

It costs time and nothing else: whether a step succeeded does not depend on where it ran. Estimates are compared with what happened, and the last runs count most. `tugg why <task>` shows the machines, the estimates and the reason for the choice.

## Checked by simulation

Four hours of tasks from four projects, on three machines (8, 10 and 4 processors, relative speed 0.85, 1 and 0.5, memory allowances of 12, 5 and 14 GB) whose owners also use them at times. 24 random runs, 2,108 tasks for each way of choosing; estimates were off by up to 30 percent.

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
| Kubernetes, Nomad | Leave out, then score. Kubernetes can favor nodes that have the image; Nomad's score is mainly about filling machines |

tugg takes the measured speed from icecream, the time for preparation from Dask, the sizes from BuildBuddy and the owner's precedence from HTCondor. It puts them into one estimate of when a step is finished, because a person is waiting for that.
