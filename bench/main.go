// Command bench measures a running OpenFMR server. Start it with bench/run.sh.
//
// With -compare it reads two results and warns about what became clearly worse.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	clients      = 8
	patients     = 200
	observations = 2000
	duration     = 4 * time.Second // for each kind of request
)

// Result is what one run found.
type Result struct {
	Requests         []Requests `json:"requests"`
	StartMS          float64    `json:"start_ms"`
	IdleMemoryMB     float64    `json:"idle_memory_mb"`
	PeakMemoryMB     float64    `json:"peak_memory_mb"`
	ImageMB          float64    `json:"image_mb"`
	ObservationBytes float64    `json:"database_bytes_per_observation"`
}

// Requests are the numbers for one kind of request.
type Requests struct {
	Name      string  `json:"name"`
	PerSecond float64 `json:"per_second"`
	P50       float64 `json:"p50_ms"`
	P95       float64 `json:"p95_ms"`
	CPU       float64 `json:"server_cpu_ms"` // of the engine, not PostgreSQL, for each request
}

func main() {
	log.SetFlags(0)
	address := flag.String("url", "", "address of the server")
	server := flag.String("server", "", "container of the server")
	database := flag.String("database", "", "container of the database")
	out := flag.String("out", "", "also save the results in this file")
	compare := flag.Bool("compare", false, "compare two result files: before after")
	flag.Parse()
	if *compare {
		if flag.NArg() != 2 {
			log.Fatal("usage: bench -compare before.json after.json")
		}
		for _, w := range worse(load(flag.Arg(0)), load(flag.Arg(1))) {
			fmt.Println("::warning title=Benchmark::" + w) // GitHub shows these on the pull request
		}
		return
	}
	r, err := run(*address, *server, *database)
	if err != nil {
		log.Fatal(err)
	}
	r.print(os.Stdout)
	if *out != "" {
		b, _ := json.MarshalIndent(r, "", "  ")
		if err := os.WriteFile(*out, append(b, '\n'), 0o644); err != nil {
			log.Fatal(err)
		}
	}
}

func run(address, server, database string) (r Result, err error) {
	c := &client{base: address + "/demo/fhir/", http: &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: clients}}}
	if err := waitReady(address); err != nil {
		return r, err
	}
	if c.token, err = login(address); err != nil {
		return r, err
	}

	// Always the same data.
	err = c.each(patients, func(i int) error {
		_, err := c.send("PUT", fmt.Sprint("Patient/p", i), patient(i), 201)
		return err
	})
	if err != nil {
		return r, err
	}
	before, err := databaseSize(database)
	if err != nil {
		return r, err
	}
	err = c.each(observations, func(i int) error {
		_, err := c.send("PUT", fmt.Sprint("Observation/o", i), observation(i, fmt.Sprintf(`"id":"o%d",`, i)), 201)
		return err
	})
	if err != nil {
		return r, err
	}
	after, err := databaseSize(database)
	if err != nil {
		return r, err
	}
	r.ObservationBytes = float64(after-before) / observations

	// Again from the start, so that memory shows normal work and not the loading.
	if _, err := docker("restart", server); err != nil {
		return r, err
	}
	if err := waitReady(address); err != nil {
		return r, err
	}
	if r.StartMS, err = startTime(server); err != nil {
		return r, err
	}
	if c.token, err = login(address); err != nil { // the key was new too
		return r, err
	}
	idle, err := readUsage(server)
	if err != nil {
		return r, err
	}
	r.IdleMemoryMB = idle.memoryMB

	for _, k := range []struct {
		name string
		do   func(n int) error
	}{
		{"read", func(n int) error {
			_, err := c.send("GET", fmt.Sprint("Observation/o", rand.IntN(observations)), "", 200)
			return err
		}},
		{"search: one patient's results by code", func(n int) error {
			o := rand.IntN(observations)
			_, err := c.send("GET", "Observation?patient=p"+strconv.Itoa(o%patients)+"&code="+url.QueryEscape("http://loinc.org|"+codes[o%len(codes)]), "", 200)
			return err
		}},
		{"search: patients by name", func(n int) error {
			_, err := c.send("GET", "Patient?name=example"+strconv.Itoa(rand.IntN(patients)), "", 200)
			return err
		}},
		{"$validate", func(n int) error {
			_, err := c.send("POST", "Observation/$validate", observation(n, ""), 200)
			return err
		}},
		{"create", func(n int) error {
			_, err := c.send("POST", "Observation", observation(n, ""), 201)
			return err
		}},
		{"update", func(n int) error {
			id := n % observations
			_, err := c.send("PUT", fmt.Sprint("Observation/o", id), observation(n, fmt.Sprintf(`"id":"o%d",`, id)), 200)
			return err
		}},
	} {
		x, err := measure(server, k.name, k.do)
		if err != nil {
			return r, fmt.Errorf("%s: %w", k.name, err)
		}
		r.Requests = append(r.Requests, x)
	}
	end, err := readUsage(server)
	if err != nil {
		return r, err
	}
	r.PeakMemoryMB = end.peakMB
	size, err := docker("image", "inspect", "-f", "{{.Size}}", must(docker("inspect", "-f", "{{.Image}}", server)))
	if err != nil {
		return r, err
	}
	n, err := strconv.ParseFloat(size, 64)
	r.ImageMB = n / 1e6
	return r, err
}

// measure sends one kind of request from several clients at once.
func measure(server, name string, do func(n int) error) (r Requests, err error) {
	before, err := readUsage(server)
	if err != nil {
		return r, err
	}
	var next atomic.Int64
	var mu sync.Mutex
	var all []time.Duration
	var failed error
	var wg sync.WaitGroup
	start := time.Now()
	for range clients {
		wg.Go(func() {
			var own []time.Duration
			var err error
			for err == nil && time.Since(start) < duration {
				at := time.Now()
				err = do(int(next.Add(1)))
				own = append(own, time.Since(at))
			}
			mu.Lock()
			defer mu.Unlock()
			all, failed = append(all, own...), errors.Join(failed, err)
		})
	}
	wg.Wait()
	took := time.Since(start)
	if failed != nil {
		return r, failed
	}
	after, err := readUsage(server)
	if err != nil {
		return r, err
	}
	slices.Sort(all)
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	return Requests{
		Name: name, PerSecond: float64(len(all)) / took.Seconds(),
		P50: ms(all[len(all)/2]), P95: ms(all[len(all)*95/100]),
		CPU: ms(after.cpu-before.cpu) / float64(len(all)),
	}, nil
}

func (r Result) print(w io.Writer) {
	fmt.Fprintf(w, "| Request | Per second | Half are faster than | 95%% are faster than | Engine CPU for each |\n|---|--:|--:|--:|--:|\n")
	for _, x := range r.Requests {
		fmt.Fprintf(w, "| %s | %.0f | %.1f ms | %.1f ms | %.2f ms |\n", x.Name, x.PerSecond, x.P50, x.P95, x.CPU)
	}
	fmt.Fprintf(w, "\n| Resource | |\n|---|--:|\n| Time to start | %.0f ms |\n| Memory at rest | %.0f MB |\n| Most memory used | %.0f MB |\n| Container image | %.1f MB |\n| Database space for each Observation | %.0f bytes |\n",
		r.StartMS, r.IdleMemoryMB, r.PeakMemoryMB, r.ImageMB, r.ObservationBytes)
}

// worse lists what is clearly worse. Times differ from run to run even without a change, so
// they get more room than sizes.
func worse(before, after Result) (list []string) {
	check := func(what string, was, is, room float64) {
		if was > 0 && is > was*(1+room) {
			list = append(list, fmt.Sprintf("%s went from %.2f to %.2f (+%.0f%%)", what, was, is, (is/was-1)*100))
		}
	}
	for _, b := range before.Requests {
		for _, a := range after.Requests {
			if a.Name == b.Name {
				check(a.Name+": median time in ms", b.P50, a.P50, 0.30)
				check(a.Name+": engine CPU in ms", b.CPU, a.CPU, 0.20)
			}
		}
	}
	check("start time in ms", before.StartMS, after.StartMS, 0.50)
	check("memory at rest in MB", before.IdleMemoryMB, after.IdleMemoryMB, 0.15)
	check("most memory used in MB", before.PeakMemoryMB, after.PeakMemoryMB, 0.25)
	check("container image in MB", before.ImageMB, after.ImageMB, 0.10)
	check("database bytes for each Observation", before.ObservationBytes, after.ObservationBytes, 0.10) // PostgreSQL grows its files in steps
	return list
}

func load(file string) (r Result) {
	b, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	if err != nil {
		log.Fatal(err)
	}
	return r
}

type client struct {
	base, token string
	http        *http.Client
}

func (c *client) send(method, path, body string, want int) ([]byte, error) {
	r, err := http.NewRequest(method, c.base+path, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("Content-Type", "application/fhir+json")
	res, err := c.http.Do(r)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err == nil && res.StatusCode != want {
		err = fmt.Errorf("%s %s: status %d: %.300s", method, path, res.StatusCode, b)
	}
	return b, err
}

// each runs do for 0 to n-1, from several clients at once.
func (c *client) each(n int, do func(int) error) error {
	var next atomic.Int64
	errs := make([]error, clients)
	var wg sync.WaitGroup
	for w := range clients {
		wg.Go(func() {
			for errs[w] == nil {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				errs[w] = do(i)
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

func login(address string) (string, error) {
	res, err := http.Post(address+"/dev/token", "", nil)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var answer struct {
		Token string `json:"access_token"`
	}
	err = json.NewDecoder(res.Body).Decode(&answer)
	return answer.Token, err
}

func waitReady(address string) error {
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if res, err := http.Get(address + "/readyz"); err == nil {
			res.Body.Close()
			if res.StatusCode == 200 {
				return nil
			}
		}
	}
	return errors.New("the server did not start within a minute")
}

type usage struct {
	cpu              time.Duration
	memoryMB, peakMB float64
}

// readUsage asks Linux what the server has used. The server's image has no shell, so this looks from another container.
func readUsage(server string) (u usage, err error) {
	out, err := docker("run", "--rm", "--pid", "container:"+server, "postgres:18-alpine",
		"sh", "-c", "cut -d' ' -f14,15 /proc/1/stat; grep -E 'VmHWM|VmRSS' /proc/1/status")
	if err != nil {
		return u, err
	}
	f := strings.Fields(out) // user system VmHWM: n kB VmRSS: n kB
	if len(f) != 8 {
		return u, fmt.Errorf("unexpected usage: %q", out)
	}
	number := func(i int) float64 { n, _ := strconv.ParseFloat(f[i], 64); return n }
	u.cpu = time.Duration(number(0)+number(1)) * 10 * time.Millisecond // Linux counts in 1/100 seconds
	u.peakMB, u.memoryMB = number(3)/1024, number(6)/1024
	return u, nil
}

// startTime is how long the server took from its start until it listened.
func startTime(server string) (float64, error) {
	started, err := time.Parse(time.RFC3339Nano, must(docker("inspect", "-f", "{{.State.StartedAt}}", server)))
	if err != nil {
		return 0, err
	}
	out, err := exec.Command("docker", "logs", "--since", started.Format(time.RFC3339Nano), server).CombinedOutput()
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(out)) {
		var entry struct {
			Time time.Time `json:"time"`
			Msg  string    `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Msg == "listening" {
			return float64(entry.Time.Sub(started).Microseconds()) / 1000, nil
		}
	}
	return 0, errors.New("the server's log does not say when it started")
}

func databaseSize(database string) (int64, error) {
	out, err := docker("exec", database, "psql", "-U", "postgres", "-d", "openfmr_dev", "-Atc", "SELECT pg_database_size(current_database())")
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(out, 10, 64)
}

func docker(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		err = fmt.Errorf("docker %s: %s", args[0], exit.Stderr)
	}
	return strings.TrimSpace(string(out)), err
}

func must(s string, err error) string {
	if err != nil {
		log.Fatal(err)
	}
	return s
}

var codes = []string{"718-7", "2345-7", "2160-0", "2951-2", "2823-3", "4548-4", "6690-2", "777-3", "8867-4", "8310-5"}

func patient(i int) string {
	return fmt.Sprintf(`{"resourceType":"Patient","id":"p%d","identifier":[{"system":"https://example.org/ids","value":"%d"}],
		"active":true,"name":[{"use":"official","family":"Example%d","given":["Asha"]}],"gender":"female","birthDate":"%d-05-06"}`, i, i, i, 1930+i%90)
}

func observation(i int, id string) string {
	return fmt.Sprintf(`{"resourceType":"Observation",%s"status":"final",
		"category":[{"coding":[{"system":"http://terminology.hl7.org/CodeSystem/observation-category","code":"laboratory","display":"Laboratory"}]}],
		"code":{"coding":[{"system":"http://loinc.org","code":"%s"}]},"subject":{"reference":"Patient/p%d"},
		"effectiveDateTime":"2026-%02d-%02dT09:30:00Z",
		"valueQuantity":{"value":%d.%d,"unit":"mg/dL","system":"http://unitsofmeasure.org","code":"mg/dL"}}`,
		id, codes[i%len(codes)], i%patients, i%12+1, i%28+1, i%200+1, i%10)
}
