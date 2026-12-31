// Command measure loads a made-up code system into an empty database, and measures speed, memory and disk.
// Everyone can repeat it: go run ./cmd/measure
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr-terminology/internal/sample"
)

const sct = "http://snomed.info/sct"

func main() {
	concepts := flag.Int("concepts", 500_000, "how many made-up concepts; SNOMED CT has about 500,000 with retired ones")
	times := flag.Int("times", 200, "how often each question is asked, each time about something else; slow ones less often")
	flag.Parse()
	if err := run(*concepts, *times); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func run(concepts, times int) error {
	if concepts < 1000 || times < 20 {
		return errors.New("use at least 1000 concepts and 20 times")
	}
	// Ctrl+C stops the programs that this one started, and then removes the files.
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	address := os.Getenv("OPENFMR_TERMINOLOGY_DATABASE_URL")
	db, err := pgx.Connect(ctx, address)
	if err != nil {
		return errors.New("the database in OPENFMR_TERMINOLOGY_DATABASE_URL can't be reached")
	}
	defer db.Close(context.WithoutCancel(ctx))
	var tables int
	var postgres string
	if err := db.QueryRow(ctx, "SELECT count(*), current_setting('server_version') FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema')").Scan(&tables, &postgres); err != nil {
		return err
	}
	if tables > 0 {
		return errors.New("this database is not empty. Make a new one for measuring")
	}
	dir, err := os.MkdirTemp("", "openfmr-measure-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	program := filepath.Join(dir, "program")
	command := func(args ...string) *exec.Cmd {
		c := exec.CommandContext(ctx, program, args...)
		c.Env = append(os.Environ(), "OPENFMR_TERMINOLOGY_READ_TOKEN=")
		return c
	}
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", program, "./cmd/openfmr-terminology").CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	release := filepath.Join(dir, "release")
	if err := (sample.SNOMED{Concepts: concepts, Date: "20260101", Maps: true}).Write(release); err != nil {
		return err
	}
	if out, err := command("migrate").CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	fmt.Printf("%s/%s, %d processors, PostgreSQL %s, %d made-up concepts\n\n", runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), postgres, concepts)
	var before, after int64
	size := func(n *int64) error { return db.QueryRow(ctx, "SELECT pg_database_size(current_database())").Scan(n) }
	if err := size(&before); err != nil {
		return err
	}
	start, load := time.Now(), command("load", "snomed", "-complete", "-rights-confirmed-by", "Measuring made-up codes", release)
	if out, err := load.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	took := time.Since(start)
	if err := size(&after); err != nil {
		return err
	}
	fmt.Printf("Loading          %.1f s\nMemory to load   %d MB, without PostgreSQL\nDisk             %d MB\n\n", took.Seconds(), memory(load), (after-before)>>20)

	server := command("serve", "-listen", "127.0.0.1:0")
	out, err := server.StdoutPipe()
	if err != nil {
		return err
	}
	if err := server.Start(); err != nil {
		return err
	}
	defer func() { _ = server.Process.Kill(); _ = server.Wait() }()
	line, _ := bufio.NewReader(out).ReadString('\n')
	_, base, ok := strings.Cut(strings.TrimSpace(line), "The FHIR address is ")
	if !ok {
		return errors.New("the server did not start")
	}
	code := func(i int) string { return sample.ID(20+i*(concepts-40)/times, "10") }
	fmt.Printf("%-42s %8s %8s %8s %8s\n", "Milliseconds, one question at a time", "median", "95%", "slowest", "asked")
	for _, q := range []struct {
		name, path string
		ask        func(i int) []string
	}{
		{"Is this code right?", "/CodeSystem/$validate-code", func(i int) []string { return []string{"url", sct, "code", code(i)} }},
		{"What does it mean?", "/CodeSystem/$lookup", func(i int) []string { return []string{"system", sct, "code", code(i)} }},
		{"Is it under another one?", "/CodeSystem/$subsumes", func(i int) []string { return []string{"system", sct, "codeA", sample.ID(8, "10"), "codeB", code(i)} }},
		{"Is it in this value set?", "/ValueSet/$validate-code", func(i int) []string {
			return []string{"url", sct + "?fhir_vs=isa/" + sample.ID(8, "10"), "system", sct, "code", code(i)}
		}},
		{"List 20 codes under one", "/ValueSet/$expand", func(i int) []string { return []string{"url", sct + "?fhir_vs=isa/" + code(i), "count", "20"} }},
		{"Search for a number in a name", "/ValueSet/$expand", func(i int) []string {
			return []string{"url", sct + "?fhir_vs", "filter", fmt.Sprintf("find %d", 1000+i), "count", "20"}
		}},
		{"Search for a very common word", "/ValueSet/$expand", func(i int) []string {
			return []string{"url", sct + "?fhir_vs", "filter", "finding"[:3+i%5], "count", "20"}
		}},
		{"Translate", "/ConceptMap/$translate", func(i int) []string {
			return []string{"url", sct + "?fhir_cm=" + sample.SameAs, "system", sct, "code", code(i)}
		}},
	} {
		var all []float64
		// The first questions are not counted, so that PostgreSQL has read its files. Slow ones are asked less often.
		warm := times / 4
		for i, begin := 0, time.Now(); i < times+warm; i++ {
			if slow := time.Since(begin) > 8*time.Second; slow && i < warm {
				warm = i
			} else if slow && len(all) >= 20 {
				break
			}
			v := url.Values{}
			p := q.ask(i % times)
			for j := 0; j < len(p); j += 2 {
				v.Set(p[j], p[j+1])
			}
			start := time.Now()
			r, err := http.Get(base + q.path + "?" + v.Encode())
			if err != nil {
				return err
			}
			b, err := io.ReadAll(r.Body)
			r.Body.Close()
			if err != nil || r.StatusCode != 200 || !json.Valid(b) {
				return fmt.Errorf("%s: %s", q.name, r.Status)
			}
			if i >= warm {
				all = append(all, float64(time.Since(start).Microseconds())/1000)
			}
		}
		slices.Sort(all)
		fmt.Printf("%-42s %8.1f %8.1f %8.1f %8d\n", q.name, all[len(all)/2], all[len(all)*95/100], all[len(all)-1], len(all))
	}
	_ = server.Process.Signal(syscall.SIGTERM)
	_ = server.Wait()
	fmt.Printf("\nMemory to answer %d MB, without PostgreSQL\n", memory(server))
	return nil
}

// memory is the most that a program used, in MB.
func memory(c *exec.Cmd) int64 {
	u, ok := c.ProcessState.SysUsage().(*syscall.Rusage)
	if !ok {
		return 0
	}
	if runtime.GOOS == "darwin" {
		return int64(u.Maxrss) >> 20
	}
	return int64(u.Maxrss) >> 10
}
