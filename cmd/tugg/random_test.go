package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/ledger"
)

// TestAtRandom runs many tasks while connections, the coordinator and containers come to harm
// at random moments. Whatever happens, nothing that did not run to its end counts as a success,
// logs are whole, a command that has used the network is not run twice, every task ends, and
// nothing is left behind.
//
// TUGG_TEST_RANDOM is for how long, and TUGG_TEST_SEED repeats a choice of tasks and harm. The
// moments are not the same again.
func TestAtRandom(t *testing.T) {
	t.Parallel()
	lasting, chance := randomly(t)
	jobs, commands := newJobs(20+int(lasting/time.Second)*4, chance)
	env, pids := fakeSSH(t)
	p := newPlaceOn(t, "worker.example.com", commands, env...)
	p.write("work.sh", workScript)
	if n, err := strconv.Atoi(strings.Join(askDocker("info", "--format", "{{.NCPU}}"), "")); err == nil && n > 4 {
		p.expect(0, nil, "worker", "add", "worker.example.com", "--memory", "1GB", "--cpus", strconv.Itoa(n-2))
	}
	p.expect(0, nil, "true") // makes the environment
	h := &harm{place: p, pids: pids, chance: chance, hurt: map[int64]bool{}, times: map[string]int{}}
	jobs = p.underHarm(jobs, lasting, 1500*time.Millisecond, 90*time.Second, chance, h.do)
	t.Logf("%d tasks, and harm: %v", len(jobs), h.times)

	marks := counted(p.expect(0, nil, "cat", "/cache/marks"))
	p.checkAll(jobs, h.hurt, marks)

	// A new connection is where the coordinator removes what is left.
	cut(t, pids)
	p.expect(0, nil, "true")
	for _, list := range [][]string{{"ps", "--all", "--format", "{{.Names}}"}, {"volume", "ls", "--format", "{{.Name}}"}} {
		for _, name := range askDocker(append(list, "--filter", "label=tugg="+p.installation())...) {
			if ofAttempt.MatchString(name) || strings.Contains(name, "-talk-") {
				t.Errorf("%s is left on the worker", name)
			}
		}
	}
	if n := running(t, pids); n > 1 {
		t.Errorf("%d connections are open, want one", n)
	}
}

// randomly says for how long harm is done, and gives what chooses it.
func randomly(t *testing.T) (time.Duration, *rand.Rand) {
	lasting := 15 * time.Second
	if text := os.Getenv("TUGG_TEST_RANDOM"); text != "" {
		var err error
		if lasting, err = time.ParseDuration(text); err != nil {
			t.Fatal(err)
		}
	}
	seed := uint64(time.Now().UnixNano())
	if text := os.Getenv("TUGG_TEST_SEED"); text != "" {
		var err error
		if seed, err = strconv.ParseUint(text, 10, 64); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("TUGG_TEST_SEED=%d", seed)
	return lasting, rand.New(rand.NewPCG(seed, 0))
}

// newJobs returns jobs, and what the project file says about their commands.
func newJobs(n int, chance *rand.Rand) ([]*job, string) {
	jobs := make([]*job, n)
	var commands strings.Builder
	for i := range jobs {
		jobs[i] = newJob(i, chance)
		fmt.Fprintf(&commands, "[command.%q]\noutputs = [\"out/%d\"]\nmemory = \"64MB\"\ncpus = 1\n", strings.Join(jobs[i].command(), " "), i)
	}
	return jobs, commands.String()
}

// underHarm runs jobs as long as harm is done, and waits for their ends. It returns those that were begun.
// The pauses between two harms are short ones more often than long ones.
func (p *place) underHarm(jobs []*job, lasting, longest, patient time.Duration, chance *rand.Rand, harm func()) []*job {
	p.t.Helper()
	// The commands are given in another order than harm is done, by several people at once.
	over := make(chan struct{})
	todo := make(chan *job)
	var people sync.WaitGroup
	for range 8 {
		people.Go(func() {
			for j := range todo {
				j.run(p)
			}
		})
	}
	given := make(chan int, 1)
	go func() {
		n := 0
		defer func() { close(todo); given <- n }()
		for ; n < len(jobs); n++ {
			select {
			case todo <- jobs[n]:
			case <-over:
				return
			}
		}
	}()
	for end := time.Now().Add(lasting); time.Now().Before(end); {
		part := chance.Float64()
		time.Sleep(50*time.Millisecond + time.Duration(part*part*float64(longest)))
		harm()
	}
	close(over)
	jobs = jobs[:<-given]
	done := make(chan struct{})
	go func() { people.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(patient):
		out, _ := p.tugg("status")
		p.t.Fatalf("%v after the last harm, tasks have not ended:\n%s", patient, out)
	}
	return jobs
}

// counted says how often each line is there.
func counted(text string) map[string]int {
	marks := map[string]int{}
	for line := range strings.Lines(text) {
		marks[strings.TrimSpace(line)]++
	}
	return marks
}

func (p *place) checkAll(jobs []*job, hurt map[int64]bool, marks map[string]int) {
	p.t.Helper()
	if n := marks["two at once"]; n > 0 {
		p.t.Errorf("%d times, a step had a cache that another one still used", n)
	}
	attempts, records := p.records()
	ends := map[api.State]int{}
	for _, j := range jobs {
		ends[j.check(p, records, attempts, hurt, marks)]++
	}
	p.t.Logf("the tasks ended as: %v", ends)
}

const workScript = `
id=$1 lines=$2 code=$3 net=$4
exec 9>>own/lock
flock -n 9 || echo "two at once" >> /cache/marks
echo "start $id" >> /cache/marks
if [ $net = net ]; then
	echo x | nc -u -w1 192.0.2.1 9
	echo "net $id" >> /cache/marks
fi
i=0
while [ $i -lt $lines ]; do
	i=$((i+1))
	echo "line $id $i"
	sleep 0.05
done
mkdir -p out
echo "whole $id" > out/$id
echo "end $id" >> /cache/marks
exit $code
`

// A job is a command and what became of it.
type job struct {
	id, lines, code int
	network         bool
	cancel          time.Duration // after which it is canceled, if it is not zero

	out  watched
	exit int
	task int64
}

func newJob(id int, chance *rand.Rand) *job {
	j := &job{id: id, lines: chance.IntN(60), network: chance.IntN(3) == 0}
	if chance.IntN(3) == 0 {
		j.code = 3
	}
	if chance.IntN(5) == 0 {
		j.lines = 4000 // it ends in no other way
		j.cancel = time.Duration(1+chance.IntN(3000)) * time.Millisecond
	}
	return j
}

func (j *job) command() []string {
	net := "none"
	if j.network {
		net = "net"
	}
	return []string{"sh", "work.sh", strconv.Itoa(j.id), strconv.Itoa(j.lines), strconv.Itoa(j.code), net}
}

// A watched buffer can be read while a program writes to it.
type watched struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (w *watched) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.text.Write(b)
}

func (w *watched) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.text.String()
}

var taskNumber = regexp.MustCompile(`(?m)^tugg: task (\d+): `)

// run gives the command until a coordinator takes it, and sees it to its end.
func (j *job) run(p *place) {
	for {
		c := exec.Command(p.program, j.command()...)
		c.Dir, c.Env, c.Stdout, c.Stderr = p.project, p.env, &j.out, &j.out
		if err := c.Start(); err != nil {
			p.t.Error(err)
			return
		}
		ended := make(chan struct{})
		go func() { _ = c.Wait(); close(ended) }()
		if j.cancel > 0 {
			j.callOff(p, ended)
		}
		<-ended
		j.exit = c.ProcessState.ExitCode()
		if found := taskNumber.FindStringSubmatch(j.out.String()); found != nil {
			j.task, _ = strconv.ParseInt(found[1], 10, 64)
			return
		}
		if !strings.Contains(j.out.String(), "nothing listens") {
			p.t.Errorf("job %d was not taken:\n%s", j.id, j.out.String())
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (j *job) callOff(p *place, ended chan struct{}) {
	for {
		found := taskNumber.FindStringSubmatch(j.out.String())
		if found != nil {
			time.Sleep(j.cancel)
			for exec.CommandContext(context.Background(), "env", append(slices.Clone(p.env), p.program, "cancel", found[1])...).Run() != nil {
				time.Sleep(50 * time.Millisecond)
			}
			return
		}
		select {
		case <-ended:
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// check compares what a person saw with what happened.
func (j *job) check(p *place, records map[int64]api.Task, attempts map[int64][]int64, hurt map[int64]bool, marks map[string]int) api.State {
	if j.task == 0 {
		return ""
	}
	record, out := records[j.task], j.out.String()
	bad := func(format string, a ...any) {
		p.t.Errorf("job %d, task %d, %s, attempts %v: %s\n%s", j.id, j.task, record.State, attempts[j.task], fmt.Sprintf(format, a...), out)
	}
	harmed := 0
	for _, a := range attempts[j.task] {
		if hurt[a] {
			harmed++
		}
	}

	// What was printed after the last beginning is the log of the attempt that counts.
	var parts [][]int
	parts = append(parts, nil)
	short := false
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, "tugg: It was interrupted and runs again") {
			parts = append(parts, nil)
		}
		short = short || strings.HasPrefix(line, "tugg: The end of the log can be missing")
		if rest, ok := strings.CutPrefix(line, "line "+strconv.Itoa(j.id)+" "); ok {
			n, err := strconv.Atoi(strings.TrimSpace(rest))
			if err != nil {
				bad("a line is torn: %q", line)
			}
			parts[len(parts)-1] = append(parts[len(parts)-1], n)
		}
	}
	for _, part := range parts {
		for i, n := range part {
			if n != i+1 {
				bad("line %d comes where %d should", n, i+1)
				break
			}
		}
	}
	last := len(parts[len(parts)-1])

	starts, id := marks[fmt.Sprintf("start %d", j.id)], j.id
	switch {
	case starts > 1+harmed:
		bad("it was started %d times, and harmed %d times", starts, harmed)
	case marks[fmt.Sprintf("net %d", id)] > 1:
		bad("it used the network %d times", marks[fmt.Sprintf("net %d", id)])
	}
	switch record.State {
	case api.Succeeded, api.Failed:
		if record.Exit != j.code || j.exit != j.code || (record.State == api.Succeeded) != (j.code == 0) {
			bad("the command ends with %d, recorded is %d, and tugg ended with %d", j.code, record.Exit, j.exit)
		}
		if marks[fmt.Sprintf("end %d", id)] == 0 {
			bad("it did not come to its end")
		}
		if last != j.lines && !short {
			bad("%d lines were shown, want %d", last, j.lines)
		}
		if record.State == api.Succeeded {
			b, err := os.ReadFile(filepath.Join(p.project, "out", strconv.Itoa(id)))
			if err != nil || string(b) != fmt.Sprintf("whole %d\n", id) {
				bad("the output is %q, %v", b, err)
			}
		}
	case api.Interrupted:
		if harmed == 0 || j.exit != unfinished {
			bad("it was not harmed, or tugg ended with %d", j.exit)
		}
	case api.Canceled:
		if j.cancel == 0 || j.exit != unfinished {
			bad("nobody canceled it, or tugg ended with %d", j.exit)
		}
	default:
		bad("this must not happen")
	}

	// Who asks later sees the same.
	later, code := p.tugg("log", strconv.FormatInt(j.task, 10))
	if a, b := lasting(out), lasting(later); a != b || code != j.exit {
		bad("tugg log ended with %d and shows something else:\n%s", code, later)
	}
	return record.State
}

// lasting leaves out what tugg says only at the moment.
func lasting(out string) string {
	var all strings.Builder
	for line := range strings.Lines(out) {
		if !taskNumber.MatchString(line) && !strings.HasPrefix(line, "tugg: The coordinator has stopped") && !strings.Contains(line, "nothing listens") && !strings.Contains(line, "tugg: Files brought back") {
			all.WriteString(line)
		}
	}
	return all.String()
}

// records returns the attempts of each task, and the tasks.
func (p *place) records() (map[int64][]int64, map[int64]api.Task) {
	p.t.Helper()
	path := filepath.Join(p.dir, "records.db")
	l, err := ledger.Open(path)
	if err != nil {
		p.t.Fatal(err)
	}
	defer l.Close()
	all, err := l.Tasks(1 << 20)
	if err != nil {
		p.t.Fatal(err)
	}
	tasks := map[int64]api.Task{}
	for _, one := range all {
		tasks[one.ID] = one
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		p.t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("SELECT id, task FROM attempts ORDER BY id")
	if err != nil {
		p.t.Fatal(err)
	}
	defer rows.Close()
	attempts := map[int64][]int64{}
	for rows.Next() {
		var id, task int64
		if err := rows.Scan(&id, &task); err != nil {
			p.t.Fatal(err)
		}
		attempts[task] = append(attempts[task], id)
	}
	if err := rows.Err(); err != nil {
		p.t.Fatal(err)
	}
	return attempts, tasks
}

// Harm is what can happen to tugg from outside.
type harm struct {
	*place
	pids   string
	chance *rand.Rand
	hurt   map[int64]bool // attempts whose container was ended
	times  map[string]int
}

var ofAttempt = regexp.MustCompile(`-a(\d+)$`)

func askDocker(args ...string) []string {
	out, _ := exec.Command("docker", args...).Output() // what it works on can be gone already
	return strings.Fields(string(out))
}

// container picks a running container, and notes the harm if it is one of an attempt.
func (h *harm) container(attempt, ends bool) string {
	names := askDocker("ps", "--format", "{{.Names}}", "--filter", "label=tugg="+h.installation())
	names = slices.DeleteFunc(names, func(name string) bool { return ofAttempt.MatchString(name) != attempt })
	if len(names) == 0 {
		return ""
	}
	name := names[h.chance.IntN(len(names))]
	if found := ofAttempt.FindStringSubmatch(name); found != nil && ends {
		id, _ := strconv.ParseInt(found[1], 10, 64)
		h.hurt[id] = true
	}
	return name
}

func (h *harm) do() {
	moment := func(most int) { time.Sleep(time.Duration(h.chance.IntN(most)) * time.Millisecond) }
	all := []struct {
		name   string
		weight int
		do     func() bool
	}{
		{"connection cut", 6, func() bool { return cut(h.t, h.pids) > 0 }},
		{"worker away", 1, func() bool {
			away := filepath.Join(h.pids, "away")
			if err := os.WriteFile(away, nil, 0o600); err != nil {
				h.t.Fatal(err)
			}
			cut(h.t, h.pids)
			moment(4000)
			return os.Remove(away) == nil
		}},
		{"worker restarted", 1, func() bool {
			away := filepath.Join(h.pids, "away")
			if err := os.WriteFile(away, nil, 0o600); err != nil {
				h.t.Fatal(err)
			}
			cut(h.t, h.pids)
			names := askDocker("ps", "--format", "{{.Names}}", "--filter", "label=tugg="+h.installation())
			for _, name := range names {
				if found := ofAttempt.FindStringSubmatch(name); found != nil {
					id, _ := strconv.ParseInt(found[1], 10, 64)
					h.hurt[id] = true
				}
			}
			how := []string{"kill", "stop"}[h.chance.IntN(2)]
			if len(names) > 0 {
				askDocker(append([]string{how}, names...)...)
			}
			moment(2000)
			return os.Remove(away) == nil && len(names) > 0
		}},
		{"coordinator killed", 5, func() bool {
			h.stop(os.Kill)
			moment(800)
			for try := 0; running(h.t, h.pids) > 0; try++ {
				if try == 100 {
					h.t.Error("a killed coordinator leaves its connections open")
					cut(h.t, h.pids)
				}
				time.Sleep(20 * time.Millisecond)
			}
			h.start()
			return true
		}},
		{"coordinator stopped", 1, func() bool { h.stop(os.Interrupt); moment(800); h.start(); return true }},
		{"container killed", 2, func() bool {
			name := h.container(true, true)
			return name != "" && len(askDocker("kill", name)) > 0
		}},
		{"container stopped", 2, func() bool {
			name := h.container(true, true)
			return name != "" && len(askDocker("stop", name)) > 0
		}},
		{"container removed", 1, func() bool {
			name := h.container(true, true)
			return name != "" && len(askDocker("rm", "--force", name)) > 0
		}},
		{"container and volume removed", 1, func() bool {
			name := h.container(true, true)
			return name != "" && len(askDocker("rm", "--force", name)) > 0 && len(askDocker("volume", "rm", name)) > 0
		}},
		{"container paused", 1, func() bool { // as when a laptop is closed
			name := h.container(true, false)
			if name == "" || len(askDocker("pause", name)) == 0 {
				return false
			}
			moment(2000)
			askDocker("unpause", name)
			return true
		}},
		{"short container killed", 2, func() bool {
			for range 40 { // it runs for a tenth of a second
				if name := h.container(false, false); name != "" && len(askDocker("kill", name)) > 0 {
					return true
				}
			}
			return false
		}},
		{"images removed", 1, func() bool {
			ids := askDocker("images", "--quiet", "--filter", "label=tugg="+h.installation())
			return len(ids) > 0 && len(askDocker(append([]string{"rmi", "--force"}, ids...)...)) > 0
		}},
	}
	total := 0
	for _, one := range all {
		total += one.weight
	}
	pick := h.chance.IntN(total)
	for _, one := range all {
		if pick -= one.weight; pick < 0 {
			if one.do() {
				h.times[one.name]++
			}
			return
		}
	}
}

// running counts the connections that are open.
func running(t *testing.T, pids string) (n int) {
	t.Helper()
	all, err := os.ReadDir(pids)
	if err != nil {
		t.Fatal(err)
	}
	for _, one := range all {
		if pid, err := strconv.Atoi(one.Name()); err == nil && syscall.Kill(pid, 0) == nil {
			n++
		}
	}
	return n
}
