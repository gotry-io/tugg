package main

import (
	"database/sql"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotry-io/tugg/internal/ssh"
)

// In real virtual machines, from the command line to the result.
func TestVirtualMachines(t *testing.T) {
	at := os.Getenv("TUGG_TEST_VIRTUAL")
	if at == "" {
		t.Skip("TUGG_TEST_VIRTUAL names no Mac with Docker on which virtual machines can start, such as local")
	}
	p, _ := alone(t, nil)
	p.idle()
	p.stop(os.Interrupt)
	p.start() // with the new environment
	if text, err := exec.Command("git", "-C", p.project, "init", "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	p.write("tugg.toml", "") // what the first command says is not there yet
	p.say(ssh.Host(at), `memory = "4GB"`)
	p.expect(0, []string{"containers, VMs"}, "worker", "add", at)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	m := &macHarm{place: p, dir: filepath.Join(home, ".tugg", p.installation()), hurt: map[int64]bool{}, times: map[string]int{}}
	defer func() {
		p.t = t
		if out, code := p.tugg("worker", "remove", ssh.Host(at)); code != 0 {
			t.Errorf("removing the worker: %s", out)
		}
		if _, err := os.Stat(m.dir); err == nil && at == "local" {
			t.Errorf("%s is still there", m.dir)
		}
	}()
	t.Run("a project", func(t *testing.T) { p.t = t; p.startsContainers() })
	if at == "local" {
		t.Run("a machine that is cut off", func(t *testing.T) { p.t = t; m.once() })
		t.Run("harm at random", func(t *testing.T) { p.t = t; m.atRandom() })
	}
}

var ownDocker = `
[environment]
image = "` + testImage + `"
containers = true
`

func (p *place) startsContainers() {
	p.write("tugg.toml", ownDocker+`
[[environment.install]]
run = "echo a tool > /usr/local/bin/tool"
[command."sh use.sh"]
outputs = ["made"]
[command."sh much.sh"]
memory = "300MB"
`)
	p.write("text", "of the project\n")
	p.write("use.sh", `set -e
cat /usr/local/bin/tool
echo files it can open: $(ulimit -Hn)
docker run --rm -v $PWD:/here `+testImage+` sh -c "cat /here/text; echo made in a container > /here/made"
docker run -d --name web -p 8080:80 `+testImage+` sh -c 'while true; do printf "HTTP/1.0 200 OK\\r\\n\\r\\nfrom a container\\n" | nc -l -p 80; done' > /dev/null
for i in 1 2 3 4 5 6 7 8 9 10; do wget -qO- http://localhost:8080 && break; sleep 0.3; done
docker compose version > /dev/null
echo left behind: $(docker ps -aq | wc -l)
`)
	p.write("much.sh", "docker run --rm "+testImage+" sh -c 'head -c 600m /dev/zero | tail -c 600m | wc -c'\n")

	first := p.command("sh", "use.sh") // it makes the disk, which can take longer than expect waits
	out, err := first.CombinedOutput()
	for _, line := range []string{"a tool", "files it can open: 524288", "of the project", "from a container", "left behind: 1"} {
		if !strings.Contains(string(out), line+"\n") {
			p.t.Errorf("it did not write %q", line)
		}
	}
	if err != nil || p.t.Failed() {
		p.t.Fatalf("%v: %s", err, out)
	}
	if b, err := os.ReadFile(filepath.Join(p.project, "made")); err != nil || string(b) != "made in a container\n" {
		p.t.Errorf("the output is %q, %v", b, err)
	}
	if out, code := p.tugg("sh", "much.sh"); code == 0 || code == unfinished || !strings.Contains(out, "it ran out of memory") {
		p.t.Errorf("with too little memory for its container, it ended with %d: %s", code, out)
	}
	p.expect(0, []string{"0\n"}, "sh", "-c", "docker ps -aq | wc -l") // each step finds an empty one
}

// A macHarm is what can happen to the virtual machines on this Mac.
type macHarm struct {
	*place
	dir    string
	chance *rand.Rand
	hurt   map[int64]bool
	times  map[string]int
}

// kill ends processes of this installation without a warning, and says whether there were any.
func (m *macHarm) kill(which string) bool {
	return exec.Command("pkill", "-9", "-f", m.dir+which).Run() == nil
}

func (m *macHarm) once() {
	m.write("tugg.toml", ownDocker+"[[environment.install]]\nrun = \"echo cut > /cut\"\n[command.\"sh long.sh\"]\nnetwork = false\n")
	m.write("long.sh", "echo began; sleep 6; echo ended\n")
	const made = "Making the environment"
	m.expect(0, []string{made}, "true")
	if out, code := m.tugg("true"); code != 0 || strings.Contains(out, made) {
		m.t.Errorf("a machine that ended in order has lost its environment: %d, %s", code, out)
	}
	long := m.command("sh", "long.sh")
	var out watched
	long.Stdout, long.Stderr = &out, &out
	if err := long.Start(); err != nil {
		m.t.Fatal(err)
	}
	for end := time.Now().Add(time.Minute); !strings.Contains(out.String(), "began\n"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			m.t.Fatalf("it does not begin: %s", out.String())
		}
	}
	if !m.kill("/vfkit-") {
		m.t.Error("no machine runs")
	}
	if err := long.Wait(); err != nil || !strings.Contains(out.String(), "It was interrupted and runs again.") || !strings.Contains(out.String(), "ended\n") {
		m.t.Errorf("%v: %s", err, out.String())
	}
	// Files of the environment can be missing on the disk, and Docker would not notice.
	if !strings.Contains(out.String(), made) {
		m.t.Errorf("it ran again in what was there when the machine was cut off: %s", out.String())
	}
}

// atRandom is like TestAtRandom. What steps have really done is on the disks of the machines.
func (m *macHarm) atRandom() {
	lasting, chance := randomly(m.t)
	m.chance = chance
	jobs, commands := newJobs(10+int(lasting/time.Second), chance)
	m.write("tugg.toml", strings.Replace(ownDocker, "containers", "caches = [\"/cache\", \"own\"]\ncontainers", 1)+commands)
	m.write("work.sh", strings.ReplaceAll(workScript, " >> /cache/marks", " >> /cache/marks; sync")) // before the machine is cut off
	// A machine needs some seconds before it gets anywhere.
	longest := min(lasting/10, 9*time.Second)
	jobs = m.underHarm(jobs, lasting, longest, 3*time.Minute, chance, m.do)
	m.t.Logf("%d tasks, and harm: %v", len(jobs), m.times)
	if len(m.times) < 3 {
		m.t.Error("this was hardly any harm")
	}
	m.checkAll(jobs, m.hurt, counted(m.marks()))
	for try := 0; ; try++ {
		if exec.Command("pgrep", "-f", m.dir+"/vfkit-").Run() != nil {
			break
		}
		if time.Sleep(time.Second); try == 90 {
			m.t.Error("a machine runs that nobody needs")
			break
		}
	}
}

// marks reads what steps have written into the cache of each machine.
func (m *macHarm) marks() string {
	program, _ := filepath.Glob(filepath.Join(m.dir, "program-*", "tugg-virtual"))
	disk, _ := filepath.Glob(filepath.Join(m.dir, "disk-*"))
	if len(program) != 1 || len(disk) != 1 {
		m.t.Fatalf("there are the programs %v and the disks %v", program, disk)
	}
	var all watched
	var reading sync.WaitGroup
	for n := 1; n <= 16; n++ {
		number := strconv.Itoa(n)
		if _, err := os.Stat(filepath.Join(m.dir, number, "data")); err != nil {
			continue
		}
		reading.Go(func() {
			start := exec.Command(program[0], "start", number, "test", strings.TrimPrefix(filepath.Base(disk[0]), "disk-"), "2", "1024")
			if _, err := start.StdinPipe(); err != nil { // open as long as somebody waits
				m.t.Error(err)
			}
			if text, err := start.CombinedOutput(); err != nil || len(text) > 0 {
				m.t.Errorf("starting the machine %d: %v: %s", n, err, text)
				return
			}
			docker := func(args ...string) string {
				out, err := exec.Command("docker", append([]string{"--host", "unix://" + filepath.Join(m.dir, number, "docker")}, args...)...).Output()
				if err != nil {
					m.t.Errorf("docker %v in the machine %d: %v", args, n, err)
				}
				return string(out)
			}
			for name := range strings.FieldsSeq(docker("volume", "ls", "--quiet")) {
				if strings.Contains(name, "-cache-") {
					_, _ = all.Write([]byte(docker("run", "--rm", "--volume", name+":/cache", testImage, "sh", "-c", "cat /cache/marks 2>/dev/null || true")))
				}
			}
			if text, err := exec.Command(program[0], "end", number, "test").CombinedOutput(); err != nil {
				m.t.Errorf("ending the machine %d: %v: %s", n, err, text)
			}
		})
	}
	reading.Wait()
	return all.String()
}

// goingOn are the attempts of a machine that have no result.
func (m *macHarm) goingOn(number string) (all []int64) {
	n, err := strconv.Atoi(number)
	if err != nil {
		m.t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(m.place.dir, "records.db")+"?mode=ro")
	if err != nil {
		m.t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("SELECT id FROM attempts WHERE state NOT IN ('done', 'lost') AND worker LIKE ?", fmt.Sprintf("%%#%02d", n))
	if err != nil {
		m.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			m.t.Fatal(err)
		}
		all = append(all, id)
	}
	return all
}

func (m *macHarm) do() {
	// harmed does something to one of the machines that run, and notes which attempts are there.
	harmed := func(do func(number string) bool) bool {
		out, _ := exec.Command("pgrep", "-fl", m.dir+"/vfkit-").Output()
		var running []string
		for _, found := range inMachine.FindAllStringSubmatch(string(out), -1) {
			running = append(running, found[1])
		}
		if len(running) == 0 {
			return false
		}
		number := running[m.chance.IntN(len(running))]
		there := m.goingOn(number)
		done := do(number)
		for _, id := range append(there, m.goingOn(number)...) {
			m.hurt[id] = true
		}
		return done
	}
	moment := func() { time.Sleep(time.Duration(m.chance.IntN(800)) * time.Millisecond) }
	all := []struct {
		name   string
		weight int
		do     func() bool
	}{
		{"machine cut off", 5, func() bool {
			return harmed(func(number string) bool { return m.kill("/vfkit-.*/" + number + "/in-docker") })
		}},
		{"connections cut", 5, func() bool { return m.kill("/program-.*/tugg-virtual dial ") }},
		{"coordinator killed", 3, func() bool { m.stop(os.Kill); moment(); m.start(); return true }},
		{"coordinator stopped", 1, func() bool { m.stop(os.Interrupt); moment(); m.start(); return true }},
		{"tugg's part on the Mac killed", 1, func() bool {
			return harmed(func(number string) bool { return m.kill("/program-.*/tugg-virtual run " + number + " ") })
		}},
	}
	total := 0
	for _, one := range all {
		total += one.weight
	}
	pick := m.chance.IntN(total)
	for _, one := range all {
		if pick -= one.weight; pick < 0 {
			if one.do() {
				m.times[one.name]++
			}
			return
		}
	}
}

var inMachine = regexp.MustCompile(`/([0-9]+)/in-docker`)
