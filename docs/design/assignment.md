# Assignment

Which command runs where, and when.

The aim is that the person waiting has the result as early as possible. A cluster scheduler often aims to fill machines, so that fewer are needed. Here the machines are few, different, used by their owners, and already paid for.

## Labels

What a command needs to run at all, containers, a Docker of its own or macOS with a certain Xcode, is no label: tugg [finds out](macos.md#what-a-worker-offers) which workers have it, and considers no others.

A worker has a name, an architecture (`arm64`, `amd64`) and the labels [its owner gives to it](project-file.md#what-tugg-may-use), which are plain words. A command can ask for any of them, in `tugg.toml` or with `--on`, and runs only on a worker that has all of them.

- If no worker has them, the task ends at once and names the workers and their labels. Waiting would be in vain.
- If one has them and is busy or away, the task waits for it.

## What is known

**About a command,** from its last five runs, which the [runner](runner.md) measures: how long it took, how much processor time it used, and how much memory it held. The same is known of each install command of an environment.

**About a worker:**

| Known | From |
|---|---|
| Processors and memory its owner gives to tugg | [`config.toml`](project-file.md#what-tugg-may-use), or most of what it has |
| What tugg's own steps have there | The coordinator |
| What everything else uses there now | A look at the machine |
| How fast one processor is | A calculation by the runner when the worker is added, and once after each upgrade of tugg |
| Which environments it has, and which commands ran there | The coordinator's records |

**tugg looks when it has something to run.** A task that comes has all workers looked at, at the same time, and waits up to 3 seconds for that; what was seen in the 5 seconds before counts too. For a machine that takes longer to answer, what was seen in the last 30 seconds counts, or it is left out until it answers. As long as a task waits for room, tugg looks every 5 seconds, because nobody tells it when other programs end. Otherwise it looks only for `tugg status`.

A look costs a line of text over the connection that is there anyway, and half a second: how idle processors are is the difference between two readings. On Linux it tells how much memory is available too. On a Mac it does so only for steps on macOS, because containers there have a virtual machine with memory of its own. Measured in December 2026 over SSH: 0.55 seconds for a laptop, 0.7 for a network storage device.

## Choosing a machine

**Leave out** the workers without the labels, those that give less memory than the command needs, while another one gives more, those that do not answer, and those that could not get the image of the environment in the last 10 minutes while another one may.

**Estimate** for each of the others when the command would be done:

```
done = wait + prepare + run

wait     until steps before it have ended there, and enough memory and processors are free
prepare  the install commands of the environment that this worker lacks
run      pauses + work / (speed of a processor × processors it gets)
```

What a command takes and how fast a machine is are kept apart. How long a run lasted mixes them with how busy the machine was at that moment, so one slow run would speak against a machine for good. The runs on all workers together say what the command takes:

| | From its last five runs | |
|---|---|---|
| Work | Processor time, times the speed of the machine it ran on | The middle one counts |
| Pauses | The part of the run in which it did not even keep one processor busy: it slept, or waited for a server | The middle one counts. They are the same on a fast machine |
| Processors it can use | Processor time divided by duration | The highest counts, because a busy machine gives it fewer |

- **It gets** as many processors as it can use, the owner gives to tugg, and are idle at the moment, whichever is least. Other programs do not go on for ever, so they make it up to four times as long, not more.
- **Caches** can save most of the work. A worker on which the command ran before is compared with runs that were not the first on their worker, any other one with those that were.
- **The network** is not as fast everywhere. If the command used it, and ran on this worker before, the pauses are those it had here.
- **If it never ran anywhere,** 5 minutes on the strongest worker are assumed, and 1 minute for an install command.

**Take the earliest.** If that is a worker without room at the moment, the task waits for it, and later ones can use the rest. Two exceptions: nobody waits for a worker because of an assumed 5 minutes when another one can start now, and estimates closer than a tenth count as equal. Then the one that can start now wins, then the one on which the command ran before, then the one with more free memory.

**Decide late.** As long as a task waits, it belongs to no worker. The choice is made again when a step ends, a worker is added, removed or answers again, and with every look.

**Look again before it begins.** When the environment took longer than 5 seconds to make, the machine is looked at once more. If other programs have taken the memory that the command needs, the choice is made again, and the environment stays for the next time. Processors that are busy by now only make it slower.

**First come, first served.** What a task that came earlier is waiting for is not given to a later one.

**If there is no room anywhere, the task waits,** however long that takes. It says for what, and so does `tugg status`.

## Other programs come first

A step does not start where other programs leave less than a quarter of the processors it can use, or less memory than it needs. It waits, or runs elsewhere. After 10 minutes, busy processors alone do not keep it waiting any longer, since it would only be slower. Without memory it would harm the others, so for that it waits on.

A step that runs has a quarter of the usual claim on the processors, so other programs get theirs first. It is not stopped when the machine becomes busy. When the memory of a Linux machine is full all the same, the kernel ends a step before it ends a program of the owner's.

## Side by side on one machine

One worker runs several steps at once when they fit. There is no fixed number of steps, because ten short checks can fit where two test suites do not. Three limits hold together:

| Limit | Set by | When it is reached |
|---|---|---|
| Memory for all steps | The owner, per worker | The next step waits. The limits of all steps together never exceed it |
| Processors for all steps | The owner, per worker | The next step waits |
| Number of steps | 16 | The next step waits. It guards against a flood of tiny ones |

On a Mac there is a fourth for steps on macOS: [each account](macos.md#what-a-worker-offers) runs one at a time. A step that waits for an account keeps nobody from the memory meanwhile. One that runs again after an interruption keeps its account, also while its environment is made once more. [Virtual machines](virtual-machines.md#machines-on-demand) are made as they are needed, and take 512 MB each beside their step. Those [with macOS](macos-machines.md#memory) take 1 GB each beside theirs, and two can run at once.

Unless [the owner says something else](project-file.md#what-tugg-may-use), tugg takes three quarters of the memory and all processors but one, counted from what the container engine has when the worker is added. Where the owner's programs leave less than that, it takes nine tenths of the memory that is available. For a Mac that also runs steps on macOS or can start virtual machines, it takes three quarters of what the Mac has, and all steps share that. Its containers together get at most three quarters of what their engine has.

What the parts of a check weigh, measured with the checks of a Go project of 3,658 files on a laptop with 8 processors:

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

- **Processors** set aside for a step are those it kept busy on average in earlier runs: 2.6 of 8 are 3. A step that waits for a clock or a server hardly counts. One that never ran has one set aside. Too few make a step slower and do no other harm, while too many keep others waiting: the checks of two real projects kept 5.5 and 5.8 busy at their busiest tenth, and 2.9 and 2.6 on average.
- **Idle processors are used.** A step also gets those that nobody has when it starts, unless `cpus` limits it. A later step gets them as well, and then both use them.
- **Inside a step** there is often more: a test runner starts as many processes as it sees processors. A step therefore sees only the processors it was given. With Docker this takes a set of processors; a limit on processor time leaves tools seeing all of them.
- **A small step does not pass** a large one that waits for the same worker, so a large one is not kept waiting for good. Passing where it does no harm gained 2 percent in a [simulation](#checked-by-simulation), which is not worth the rule.

### Memory is lent

What a command needs is a guess, and a guess for a command that never ran. Setting aside too much keeps others waiting while the memory lies idle. So a step gets little for sure, and may use what nobody else needs.

- **Set aside** for a step is the most it held in earlier runs, plus a fifth, and 256 MB at least. One that never ran has 1 GB.
- **What nobody keeps is lent,** in equal parts, to the steps that run, except to [machines with macOS](macos-machines.md#memory), whose memory is fixed. One that is alone has all there is, or in a virtual machine [up to 2 GB more than it needs](virtual-machines.md#machines-on-demand).
- **It is taken back** when the next step comes. Each keeps what is set aside for it, or what it uses now plus 256 MB if that is more, and what is free after that is divided anew. Files that the kernel keeps in memory only to have them at hand give way. This is done every 2 seconds as long as several steps run, so one that grows gets more.
- **When the owner gives less than before,** those that run keep what is set aside for them or what they use, even if it is more than there is now. One that has declared more than its worker gives now, and has not begun, looks for another worker.
- **When there is not enough,** the next step waits, and those that run are left alone. What a step needs beyond its limit is swapped out or compressed, up to half as much again, so it gets slower.
- **When that is full as well,** the system ends the step. tugg says that it ran out of memory and ends with 125, as for every task that it could not finish: the limit was tugg's, so this says nothing about the command. The next time, more than it had is set aside.
- **`memory` in `tugg.toml`** is for a command that must not depend on any of this, such as a release. It has that much from its beginning to its end. Nothing of it is lent, nothing is swapped, and one that needs more has failed.

The coordinator changes the limit of a running step through its [engine](engines.md#operations). First some limits get smaller, then others larger, and each is recorded so that the record never says less than what the engine has. When the connection breaks in between, or another coordinator goes on, the sum is still not more than the owner gives.

**A step does not see a limit that is only tugg's guess.** Node.js and Java read the limit once, when they start, and choose by it how much they ever use. What tugg lends at that moment depends on what else runs, so the same check would pass one time and end with "out of memory" of its own the next, which looks like a failure of the command. A step therefore finds what the machine has, as in a container without a limit. If that turns out to be too much, it gets slower or tugg ends with 125, as above. `memory` in `tugg.toml` is no guess, and a step with it sees it.

| The step has | Largest heap of Node.js 26.15 | Largest heap of Java 21 |
|---|---|---|
| 1 GB, and sees it | 536 MB | 256 MB |
| 1.5 GB, and sees the 6 GB of the machine | 2,144 MB | 1,506 MB |

Seeing its 1.5 GB, the type check of a large project ended after 14 seconds, because Node.js kept to a heap of 816 MB. (December 2026.)

Of 13 steps of two real projects, 11 held at most 600 MB, and two about 4 GB: all checks of a large project, and building a program in Rust. With a fixed limit of 2 GB for a first run, two checks were ended after 270 and 805 seconds. (December 2026.)

| Product | What it does with memory that is set aside and not used |
|---|---|
| Borg | Gives it to work that may be ended, by what each job uses plus a margin. Autopilot sets the limits from earlier use |
| Nomad | Places by `memory`, and a task may use up to `memory_max` when there is room. An operator has to allow it, and a client that runs out ends such tasks |
| Kubernetes | Places by the request, and a container may use up to its limit. When a node runs out, it ends those that are furthest above their request. The limits of a running container can be changed |
| HTCondor | Nothing. A job has 128 MB unless it asks for more, and is held when it exceeds that |

tugg changes the limits of running steps like Borg, and does not end a step for another one: a person waits for each, and many use the network, so they [cannot be run again](attempts.md#after-an-interruption) by themselves.

## Limits of one step

Every step has limits, set or not, so that a mistake in one cannot take the machine from its owner or from other steps.

| Limit | Without a setting | When it is reached |
|---|---|---|
| Memory | What is set aside and [what is lent](#memory-is-lent), and half as much again swapped out | Slower first; then ended, and tugg ends with 125. With `memory` set, it has failed |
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

A model of three houses, with machines of different speed whose owners use them at times, and with four hours of tasks from four projects: tests, type checks, commands of a second, and commands that mostly wait. The amount of work varies by about a quarter from run to run. Each number is from 200 random runs, and compares the mean time until a task is done.

| Compared with the first machine that has room | A task every 100 seconds | Every 400 seconds |
|---|---|---|
| A laptop and a network storage device | -8 % | -5 % |
| A fast desktop, a laptop and a network storage device | -13 % | -2 % |
| A weak desktop, a strong server and a network storage device | -29 % | -30 % |

Each is uncertain by 2 to 3 percentage points. Taking the duration of earlier runs instead of work and pauses, and a look up to 30 seconds old, is 2 to 5 percent slower with a task every 100 seconds, and no different with one every 400.

A model of one laptop, whose commands are like those of the last days, says what dividing its memory and processors is worth. Mean of 200 random runs:

| Rule | Mean time until a task is done | Of it waiting |
|---|---|---|
| 2 GB for the first run, processors at the busiest tenth, limits that stay | 259 s | 161 s |
| 1 GB, processors on average, memory lent | 134 s | 30 s |

With more commands at once, it is 590 and 210 seconds.

These were tried in the first model and left out, because they made no difference that can be told from chance:

- measuring the speed of a machine for each number of processors, although ten of them together did only 5.5 times the work of one on a machine with two kinds;
- adding the time for sending files and starting a container to the estimate. It helped commands of a second in one of the three houses;
- expecting a step that is late to stay late.

It is a model with assumed tasks and loads, not a measurement of tugg. It says which way of choosing is better, not by how much in a real house.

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
