package source

import (
	"errors"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/openfmr/openfmr-terminology/internal/archive"
)

const loincURL = "http://loinc.org"

// loincProperties are the columns of Loinc.csv that are kept as properties.
var loincProperties = []string{
	"COMPONENT", "PROPERTY", "TIME_ASPCT", "SYSTEM", "SCALE_TYP", "METHOD_TYP", "CLASS", "CLASSTYPE",
	"STATUS", "ORDER_OBS", "EXAMPLE_UCUM_UNITS", "PanelType", "EXTERNAL_COPYRIGHT_NOTICE",
}

var variantFile = regexp.MustCompile(`^([a-z]{2})([a-z]{2})\d+linguisticvariant\.csv$`)

// LOINC reads Loinc.csv, and if they are there also the parts, answers, hierarchy and translations.
func LOINC(s *archive.Set, o Options, out Out) error {
	pick := func(name string) []archive.File {
		return find(s, func(b string) bool { return b == name })
	}
	main := pick("loinc.csv")
	if len(main) != 1 {
		return errors.New("one file Loinc.csv is needed; give the zip or folder of a LOINC release, or the file itself")
	}
	if o.Version == "" {
		return errors.New("the files don't say which version this is; name it with -version, such as 2.80")
	}
	parts, answers, tree := pick("part.csv"), pick("answerlist.csv"), pick("componenthierarchybysystem.csv")
	variants := find(s, variantFile.MatchString)

	// What was not in the files may still exist.
	unsure := []string{"LG"}
	if len(parts) == 0 {
		unsure = append(unsure, "LP")
	}
	if len(answers) == 0 {
		unsure = append(unsure, "LA", "LL")
	}
	hierarchy := ""
	if len(tree) > 0 {
		hierarchy = "is-a"
	}
	title := o.Title
	if title == "" {
		title = "LOINC"
	}
	sensitive := false
	if _, err := out.System(System{URL: loincURL, Version: o.Version, Title: title, Language: "en", Content: "complete", Hierarchy: hierarchy, Unsure: unsure, CaseSensitive: &sensitive}); err != nil {
		return err
	}
	if err := out.Stage("reading the terms", sizes(main)); err != nil {
		return err
	}
	err := lines(s, main[0], comma, []string{"LOINC_NUM", "COMPONENT", "STATUS", "LONG_COMMON_NAME"}, func(r row) error {
		code := strings.Clone(r.get("LOINC_NUM"))
		if out.Has(code) {
			return errors.New("the code is there twice")
		}
		if err := out.Concept(Concept{Code: code, Display: strings.Clone(r.get("LONG_COMMON_NAME")), Inactive: r.get("STATUS") == "DEPRECATED"}); err != nil {
			return err
		}
		for _, n := range [][2]string{{"SHORTNAME", "short"}, {"CONSUMER_NAME", "consumer"}, {"DisplayName", "display"}} {
			if t := r.get(n[0]); t != "" {
				if err := out.Name(code, Name{Language: "en", Kind: n[1], Text: strings.Clone(t)}); err != nil {
					return err
				}
			}
		}
		for _, p := range loincProperties {
			if v := r.get(p); v != "" {
				if err := out.Property(code, Property{p, "string", strings.Clone(v)}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	if err := out.Stage("reading parts and answers", sizes(parts, answers)); err != nil {
		return err
	}
	for _, f := range parts {
		err := lines(s, f, comma, []string{"PartNumber", "PartTypeName", "PartName", "Status"}, func(r row) error {
			code, name := strings.Clone(r.get("PartNumber")), strings.Clone(r.get("PartName"))
			if out.Has(code) {
				return errors.New("the code is there twice")
			}
			if err := out.Concept(Concept{Code: code, Display: name, Abstract: true, Inactive: r.get("Status") == "DEPRECATED"}); err != nil {
				return err
			}
			return out.Property(code, Property{"PartTypeName", "string", strings.Clone(r.get("PartTypeName"))})
		})
		if err != nil {
			return err
		}
	}
	for _, f := range answers {
		err := lines(s, f, comma, []string{"AnswerListId", "AnswerListName", "AnswerStringId", "DisplayText"}, func(r row) error {
			list, answer := strings.Clone(r.get("AnswerListId")), strings.Clone(r.get("AnswerStringId"))
			if !out.Has(list) {
				if err := out.Concept(Concept{Code: list, Display: strings.Clone(r.get("AnswerListName")), Abstract: true}); err != nil {
					return err
				}
			}
			if answer == "" { // the answers are defined elsewhere
				return nil
			}
			if !out.Has(answer) {
				if err := out.Concept(Concept{Code: answer, Display: strings.Clone(r.get("DisplayText"))}); err != nil {
					return err
				}
			}
			return out.Property(list, Property{"answer", "code", answer})
		})
		if err != nil {
			return err
		}
	}

	if err := out.Stage("reading the hierarchy", 2*sizes(tree)); err != nil {
		return err
	}
	for _, f := range tree {
		need := []string{"IMMEDIATE_PARENT", "CODE", "CODE_TEXT"}
		// A line may name a parent that has its own line later, so codes come first.
		err := lines(s, f, comma, need, func(r row) error {
			if out.Has(r.get("CODE")) {
				return nil
			}
			return out.Concept(Concept{Code: strings.Clone(r.get("CODE")), Display: strings.Clone(r.get("CODE_TEXT")), Abstract: true})
		})
		if err != nil {
			return err
		}
		err = lines(s, f, comma, need, func(r row) error {
			if r.get("IMMEDIATE_PARENT") == "" {
				return nil
			}
			return out.Parent(strings.Clone(r.get("CODE")), strings.Clone(r.get("IMMEDIATE_PARENT")))
		})
		if err != nil {
			return err
		}
	}
	if len(tree) == 0 {
		out.Note("there is no ComponentHierarchyBySystem.csv, so nothing is known to be under anything")
	}

	if err := out.Stage("reading the translations", sizes(variants)); err != nil {
		return err
	}
	lost := 0
	for _, f := range variants {
		m := variantFile.FindStringSubmatch(strings.ToLower(path.Base(f.Name)))
		language := m[1] + "-" + strings.ToUpper(m[2])
		err := lines(s, f, comma, []string{"LOINC_NUM", "LONG_COMMON_NAME"}, func(r row) error {
			if !out.Has(r.get("LOINC_NUM")) {
				lost++
				return nil
			}
			var had []string
			for _, n := range [][2]string{{"LinguisticVariantDisplayName", "display"}, {"LONG_COMMON_NAME", "long"}, {"SHORTNAME", "short"}} {
				t := strings.Clone(r.get(n[0]))
				if t == "" || slices.Contains(had, t) {
					continue
				}
				had = append(had, t)
				if err := out.Name(strings.Clone(r.get("LOINC_NUM")), Name{Language: language, Kind: n[1], Text: t}); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if lost > 0 {
		out.Note("%d translations belong to codes that are not in the release, and were left out", lost)
	}
	return nil
}
