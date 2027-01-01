package sample

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
)

// Extension describes a made-up national extension.
type Extension struct {
	Date  string
	Needs string // the date of the release that it builds on
}

// Module is the one of the made-up extension.
var Module = ID(70_000_000, "10")

// Write makes an extension of the release in the folder base. Like real ones, it has new concepts, and
// other versions of some rows of the release: most are newer, some are from
// the same day, and a few are older, which must not count.
func (e Extension) Write(base, dir string) error {
	r := rand.New(rand.NewPCG(9, 9))
	return filepath.Walk(base, func(name string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		b, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		all := strings.Split(strings.TrimSuffix(string(b), "\r\n"), "\r\n")
		out := all[:1:1]
		file := filepath.Base(name)
		add := func(cols ...any) {
			out = append(out, strings.TrimSuffix(fmt.Sprintf(strings.Repeat("%v\t", len(cols)), cols...), "\t"))
		}
		if strings.Contains(file, "ModuleDependency") {
			add("00000000-0000-4000-9000-000000000002", e.Date, 1, Module, "900000000000534007", core, e.Date, e.Needs)
			add("00000000-0000-4000-9000-000000000003", e.Date, 1, Module, "900000000000534007", model, e.Date, e.Needs)
		} else {
			for _, l := range all[1:] {
				cols := strings.Split(l, "\t")
				if r.IntN(12) > 0 || cols[0] == root || strings.Contains(l, core+"\t"+isA) || len(cols) < 4 {
					continue
				}
				cols[1], cols[3] = e.Date, Module
				switch r.IntN(6) {
				case 0:
					cols[1] = "20200131"
				case 1:
					cols[1] = e.Needs // the same day, and the extension counts
				}
				cols[2] = map[string]string{"0": "1", "1": "0"}[cols[2]]
				out = append(out, strings.Join(cols, "\t"))
			}
		}
		for i := range 30 {
			code := ID(70_000_000+i, "10")
			switch {
			case strings.Contains(file, "sct2_Concept_"):
				add(code, e.Date, 1, Module, "900000000000074008")
			case strings.Contains(file, "Description_Snapshot-en"):
				add(ID(70_000_000+i, "11"), e.Date, 1, Module, code, "en", "900000000000013009", fmt.Sprintf("National finding %d", i), "900000000000448009")
			case strings.Contains(file, "LanguageSnapshot"):
				add(fmt.Sprintf("00000000-0000-4000-a000-%012d", i), e.Date, 1, Module, us, ID(70_000_000+i, "11"), "900000000000548007")
			case strings.Contains(file, "Relationship_"):
				add(ID(70_000_000+i, "12"), e.Date, 1, Module, code, ID(r.IntN(20), "10"), 0, isA, "900000000000011006", "900000000000451002")
			}
		}
		to := filepath.Join(dir, strings.TrimPrefix(name, base))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		return os.WriteFile(to, []byte(strings.Join(out, "\r\n")+"\r\n"), 0o600)
	})
}
