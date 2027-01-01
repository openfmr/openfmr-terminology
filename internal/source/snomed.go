package source

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/openfmr/openfmr-terminology/internal/archive"
)

// SNOMEDDefinition is the kind of a name that is a definition.
const SNOMEDDefinition = "900000000000550004"

const (
	snomedURL = "http://snomed.info/sct"

	isA         = "116680003"
	fsn         = "900000000000003001"
	synonym     = "900000000000013009"
	definition  = SNOMEDDefinition
	preferred   = "900000000000548007"
	acceptable  = "900000000000549004"
	primitive   = "900000000000074008"
	coreModule  = "900000000000207008"
	mapsModule  = "449080006" // depends on the core, but is part of the international edition
	usEnglish   = "900000000000509007"
	langRefset  = "languagesnapshot"
	moduleTable = "moduledependencysnapshot"
)

// SNOMEDUnpublished starts the versions of releases that SNOMED International has not published, such as
// those for testing.
const SNOMEDUnpublished = "http://snomed.info/xsct"

// SmallestEdition is how many concepts a release must have to count as complete. The international edition
// has far more, with retired ones. A smaller release is a part, such as the free one for patient summaries.
const SmallestEdition = 300_000

// oneRelease reports whether these files are parts of one release: of the same day, and each for other
// content, such as sct2_Concept_Snapshot_INT_20260101.txt and sct2_Concept_Snapshot_XX1000003_20260101.txt.
func oneRelease(files []archive.File) bool {
	parts, day := map[string]bool{}, ""
	for _, f := range files {
		name := strings.Split(strings.TrimSuffix(strings.ToLower(path.Base(f.Name)), ".txt"), "_")
		date, part := name[len(name)-1], strings.Join(name[:len(name)-1], "_")
		if len(files) > 1 && (len(date) != 8 || parts[part] || day != "" && date != day) {
			return false
		}
		parts[part], day = true, date
	}
	return true
}

func eachLine(s *archive.Set, files []archive.File, need []string, fn func(row) error) error {
	for _, f := range files {
		if err := lines(s, f, tab, need, fn); err != nil {
			return err
		}
	}
	return nil
}

// SNOMED reads a release in the format RF2: the Snapshot files of one complete edition.
func SNOMED(s *archive.Set, o Options, out Out) error {
	// A folder may be Snapshot itself, so the file names decide.
	pick := func(start, kind string) []archive.File {
		return find(s, func(b string) bool {
			// Test releases start with x.
			b = strings.TrimPrefix(b, "x")
			return strings.HasPrefix(b, start) && strings.Contains(b, kind) && strings.HasSuffix(b, ".txt")
		})
	}
	concepts := pick("sct2_concept_", "snapshot")
	switch {
	case len(concepts) == 0:
		return errors.New("no file sct2_Concept_Snapshot was found; give the zip or folder of a SNOMED CT release in the format RF2")
	case !oneRelease(concepts):
		return errors.New("it has several releases in it; give one complete edition, with the international content and the national content together")
	}
	names := append(pick("sct2_description_", "snapshot"), pick("sct2_textdefinition_", "snapshot")...)
	relations, values := pick("sct2_relationship_", "snapshot"), pick("sct2_relationshipconcretevalues_", "snapshot")
	if len(names) == 0 || len(relations) != len(concepts) {
		return errors.New("the files sct2_Description_Snapshot and sct2_Relationship_Snapshot are needed too")
	}
	var refsets, languages, modules []archive.File
	for _, f := range pick("der2_", "snapshot") {
		switch b := strings.ToLower(path.Base(f.Name)); {
		case strings.Contains(b, langRefset):
			languages = append(languages, f)
		case strings.Contains(b, moduleTable):
			modules = append(modules, f)
		case strings.Contains(b, "refsetdescriptor"), strings.Contains(b, "descriptiontype"):
		default:
			refsets = append(refsets, f)
		}
	}
	version := o.Version
	if version == "" {
		var err error
		if version, err = edition(s, modules); err != nil {
			return err
		}
	} else if !strings.HasPrefix(version, snomedURL+"/") && !strings.HasPrefix(version, SNOMEDUnpublished+"/") || !strings.Contains(version, "/version/") {
		return errors.New("the version must look like http://snomed.info/sct/900000000000207008/version/20260101")
	}

	// Which text is preferred is in the language reference sets, and is needed for every name.
	if err := out.Stage("reading which names are preferred", sizes(languages)); err != nil {
		return err
	}
	var sets []string
	setAt := map[string]uint8{}
	type use struct{ preferred, acceptable uint64 } // one bit for each language reference set
	uses := map[uint64]use{}
	for _, f := range languages {
		err := lines(s, f, tab, []string{"active", "refsetId", "referencedComponentId", "acceptabilityId"}, func(r row) error {
			if r.get("active") != "1" {
				return nil
			}
			id, err := sctid(r.get("referencedComponentId"))
			if err != nil {
				return err
			}
			n, ok := setAt[r.get("refsetId")]
			if !ok {
				if _, err := sctid(r.get("refsetId")); err != nil {
					return err
				}
				if len(sets) == 64 {
					return errors.New("there are more than 64 language reference sets")
				}
				n = uint8(len(sets))
				sets = append(sets, strings.Clone(r.get("refsetId")))
				setAt[sets[n]] = n
			}
			u := uses[id]
			switch r.get("acceptabilityId") {
			case preferred:
				u.preferred |= 1 << n
			case acceptable:
				u.acceptable |= 1 << n
			default:
				return errors.New("the acceptability is neither preferred nor acceptable")
			}
			uses[id] = u
			return nil
		})
		if err != nil {
			return err
		}
	}
	bits := func(b uint64) []string {
		var list []string
		for i, set := range sets {
			if b&(1<<i) != 0 {
				list = append(list, set)
			}
		}
		return list
	}

	// The display of a code is the preferred synonym in the language of the edition, so the names are
	// read twice: first for the display, then to keep them all.
	if err := out.Stage("choosing the display names", sizes(names)); err != nil {
		return err
	}
	language := strings.ToLower(o.Language)
	if language == "" {
		language = "en"
	}
	type label struct {
		text string
		rank int
	}
	displays := map[string]label{}
	count := make([]int, 64)
	need := []string{"id", "active", "conceptId", "languageCode", "typeId", "term"}
	eachName := func(fn func(id uint64, r row) error) error {
		for _, f := range names {
			err := lines(s, f, tab, need, func(r row) error {
				if r.get("active") != "1" {
					return nil
				}
				id, err := sctid(r.get("id"))
				if err != nil {
					return err
				}
				return fn(id, r)
			})
			if err != nil {
				return err
			}
		}
		return nil
	}
	// The language reference set with the most preferred names in this language decides.
	matches := func(code string) bool {
		return strings.EqualFold(code, language) || strings.HasPrefix(language, strings.ToLower(code)+"-")
	}
	type candidate struct {
		concept, text string
		id            uint64
		kind          byte
	}
	var candidates []candidate
	err := eachName(func(id uint64, r row) error {
		kind := byte(0)
		switch r.get("typeId") {
		case fsn:
			kind = 'f'
		case synonym:
			kind = 's'
		default:
			return nil
		}
		// A national language may lack names, so English is kept for these.
		if !matches(r.get("languageCode")) && !strings.EqualFold(r.get("languageCode"), "en") {
			return nil
		}
		u := uses[id]
		if kind == 's' && u.preferred == 0 && len(sets) > 0 {
			return nil
		}
		if matches(r.get("languageCode")) {
			for i := range sets {
				if kind == 's' && u.preferred&(1<<i) != 0 {
					count[i]++
				}
			}
		} else {
			kind -= 'a' - 'A' // English instead of the language asked for
		}
		candidates = append(candidates, candidate{strings.Clone(r.get("conceptId")), strings.Clone(r.get("term")), id, kind})
		return nil
	})
	if err != nil {
		return err
	}
	best := -1
	for i, set := range sets {
		if best < 0 || count[i] > count[best] || count[i] == count[best] && set == usEnglish {
			best = i
		}
	}
	for _, c := range candidates {
		rank := 0
		switch in := best >= 0 && uses[c.id].preferred&(1<<best) != 0; {
		case c.kind == 's' && in:
			rank = 5
		case c.kind == 's':
			rank = 4
		case c.kind == 'f':
			rank = 3
		case c.kind == 'S':
			rank = 2
		default:
			rank = 1
		}
		if old, ok := displays[c.concept]; !ok || rank > old.rank || rank == old.rank && c.text < old.text {
			displays[c.concept] = label{c.text, rank}
		}
	}
	candidates = nil

	title := o.Title
	if title == "" {
		title = "SNOMED CT"
	}
	if err := out.Stage("counting the concepts", sizes(concepts)); err != nil {
		return err
	}
	total, content := 0, "complete"
	for _, f := range concepts {
		if err := lines(s, f, tab, []string{"id"}, func(row) error { total++; return nil }); err != nil {
			return err
		}
	}
	if total < SmallestEdition && !o.Complete {
		content = "fragment"
		out.Note("there are only %d concepts, so this is taken to be a part of SNOMED CT. Codes that are not in it are not known, and lists of codes are refused", total)
	}
	sensitive := true
	if _, err := out.System(System{URL: snomedURL, Version: version, Title: title, Language: language, Content: content, Hierarchy: "is-a", CaseSensitive: &sensitive}); err != nil {
		return err
	}
	if err := out.Stage("reading the concepts", sizes(concepts)); err != nil {
		return err
	}
	unnamed := 0
	err = eachLine(s, concepts, []string{"id", "effectiveTime", "active", "moduleId", "definitionStatusId"}, func(r row) error {
		code := strings.Clone(r.get("id"))
		if _, err := sctid(code); err != nil {
			return err
		}
		if out.Has(code) {
			return errors.New("the concept is there twice")
		}
		display := displays[code].text
		if display == "" {
			unnamed++
		}
		if err := out.Concept(Concept{Code: code, Display: display, Inactive: r.get("active") != "1"}); err != nil {
			return err
		}
		if err := out.Property(code, Property{"moduleId", "code", strings.Clone(r.get("moduleId"))}); err != nil {
			return err
		}
		if err := out.Property(code, Property{"effectiveTime", "string", strings.Clone(r.get("effectiveTime"))}); err != nil {
			return err
		}
		sufficient := strconv.FormatBool(r.get("definitionStatusId") != primitive)
		return out.Property(code, Property{"sufficientlyDefined", "boolean", sufficient})
	})
	if err != nil {
		return err
	}
	if unnamed > 0 {
		out.Note("%d concepts have no name", unnamed)
	}
	displays = nil

	if err := out.Stage("reading the names", sizes(names)); err != nil {
		return err
	}
	lost := 0
	err = eachName(func(id uint64, r row) error {
		if !out.Has(r.get("conceptId")) {
			lost++
			return nil
		}
		u := uses[id]
		kind := r.get("typeId")
		switch kind {
		case fsn, synonym, definition:
		default:
			if _, err := sctid(kind); err != nil {
				return err
			}
		}
		return out.Name(strings.Clone(r.get("conceptId")), Name{strings.Clone(r.get("languageCode")), strings.Clone(kind), strings.Clone(r.get("term")), bits(u.preferred), bits(u.acceptable)})
	})
	if err != nil {
		return err
	}
	if lost > 0 {
		out.Note("%d names belong to concepts that are not in the release, and were left out", lost)
	}
	uses = nil

	if err := out.Stage("reading the relationships", sizes(relations, values)); err != nil {
		return err
	}
	outside := errors.New("a relationship leads to a concept that is not in the release; this looks like a national extension without the international edition, so load the complete edition")
	err = eachLine(s, relations, []string{"active", "sourceId", "destinationId", "relationshipGroup", "typeId"}, func(r row) error {
		if r.get("active") != "1" {
			return nil
		}
		from, to, kind := strings.Clone(r.get("sourceId")), strings.Clone(r.get("destinationId")), strings.Clone(r.get("typeId"))
		if !out.Has(from) || !out.Has(to) || !out.Has(kind) {
			return outside
		}
		if kind == isA {
			return out.Parent(from, to)
		}
		group, err := strconv.ParseUint(r.get("relationshipGroup"), 10, 31)
		if err != nil {
			return errors.New("the group is not a number")
		}
		return out.Relation(Relation{Source: from, Type: kind, Target: to, Group: int(group)})
	})
	if err != nil {
		return err
	}
	for _, f := range values {
		err := lines(s, f, tab, []string{"active", "sourceId", "value", "relationshipGroup", "typeId"}, func(r row) error {
			if r.get("active") != "1" {
				return nil
			}
			from, kind := strings.Clone(r.get("sourceId")), strings.Clone(r.get("typeId"))
			if !out.Has(from) || !out.Has(kind) {
				return outside
			}
			group, err := strconv.ParseUint(r.get("relationshipGroup"), 10, 31)
			if err != nil {
				return errors.New("the group is not a number")
			}
			if r.get("value") == "" {
				return errors.New("the value is empty")
			}
			return out.Relation(Relation{Source: from, Type: kind, Value: strings.Clone(r.get("value")), Group: int(group)})
		})
		if err != nil {
			return err
		}
	}

	if err := out.Stage("reading the reference sets", sizes(refsets, mrcm(refsets))); err != nil {
		return err
	}
	if err := rules(s, refsets, out); err != nil {
		return err
	}
	strange := 0
	maps := &refsetMaps{out: out, version: version, systems: o.MapSystems, ids: map[string]int{}}
	for _, f := range refsets {
		err := lines(s, f, tab, []string{"active", "refsetId", "referencedComponentId"}, func(r row) error {
			if r.get("active") != "1" {
				return nil
			}
			// Members can also be names or relationships. These are not codes.
			if !out.Has(r.get("referencedComponentId")) {
				return nil
			}
			if !out.Has(r.get("refsetId")) {
				strange++
				return nil
			}
			if err := maps.row(r); err != nil {
				return err
			}
			// What took the place of an old concept, and the like.
			if r.has("targetComponentId") {
				p := Property{strings.Clone(r.get("refsetId")), "code", strings.Clone(r.get("targetComponentId"))}
				if err := out.Property(strings.Clone(r.get("referencedComponentId")), p); err != nil {
					return err
				}
			}
			return out.Member(strings.Clone(r.get("refsetId")), strings.Clone(r.get("referencedComponentId")))
		})
		if err != nil {
			return err
		}
	}
	if m := maps.unknown(); m != "" {
		return fmt.Errorf("-map-system names %s, but the release has no simple map with this number", m)
	}
	if strange > 0 {
		out.Note("%d members belong to reference sets that are not in the release, and were left out", strange)
	}
	return nil
}

// mrcm returns the files that have rules. They are read twice, because the rules are reference sets too.
func mrcm(refsets []archive.File) (list []archive.File) {
	for _, f := range refsets {
		if strings.Contains(strings.ToLower(path.Base(f.Name)), "mrcm") {
			list = append(list, f)
		}
	}
	return list
}

// rules reads the MRCM.
func rules(s *archive.Set, refsets []archive.File, out Out) error {
	const (
		mandatory   = "723597001"
		all         = "723596005" // content that the rule is for
		expressions = "723595009"
	)
	found := Rules{Domains: map[string]string{}}
	most := func(cardinality string) (int, error) {
		_, n, ok := strings.Cut(cardinality, "..")
		if n == "*" {
			return -1, nil
		}
		x, err := strconv.ParseUint(n, 10, 16)
		if err != nil || !ok {
			return 0, errors.New("the cardinality is not valid")
		}
		return int(x), nil
	}
	uses, ranges := false, false
	for _, f := range mrcm(refsets) {
		kind, need := strings.ToLower(path.Base(f.Name)), []string{"active", "referencedComponentId"}
		var read func(row) error
		switch {
		case strings.Contains(kind, "mrcmattributedomain"):
			uses, need = true, append(need, "domainId", "grouped", "attributeCardinality", "attributeInGroupCardinality", "ruleStrengthId", "contentTypeId")
			read = func(r row) error {
				u := Use{Attribute: strings.Clone(r.get("referencedComponentId")), Domain: strings.Clone(r.get("domainId")), Grouped: r.get("grouped") == "1"}
				var err error
				if u.Most, err = most(r.get("attributeCardinality")); err == nil {
					u.InGroup, err = most(r.get("attributeInGroupCardinality"))
				}
				found.Uses = append(found.Uses, u)
				return err
			}
		case strings.Contains(kind, "mrcmattributerange"):
			ranges, need = true, append(need, "rangeConstraint", "ruleStrengthId", "contentTypeId")
			read = func(r row) error {
				found.Ranges = append(found.Ranges, Range{strings.Clone(r.get("referencedComponentId")), strings.Clone(r.get("rangeConstraint")), r.get("contentTypeId") == expressions})
				return nil
			}
		case strings.Contains(kind, "mrcmdomain"):
			need = append(need, "domainConstraint")
			read = func(r row) error {
				found.Domains[strings.Clone(r.get("referencedComponentId"))] = strings.Clone(r.get("domainConstraint"))
				return nil
			}
		default:
			continue
		}
		err := lines(s, f, tab, need, func(r row) error {
			if r.get("active") != "1" || r.has("ruleStrengthId") && r.get("ruleStrengthId") != mandatory ||
				r.has("contentTypeId") && r.get("contentTypeId") != all && r.get("contentTypeId") != expressions {
				return nil
			}
			return read(r)
		})
		if err != nil {
			return err
		}
	}
	if uses && ranges {
		out.Rules(found)
	}
	return nil
}

// edition works out which edition this is: the module that no other module depends on.
func edition(s *archive.Set, files []archive.File) (string, error) {
	ask := errors.New("the files don't say which edition this is; name it with -version, such as http://snomed.info/sct/900000000000207008/version/20260101")
	if len(files) == 0 {
		return "", ask
	}
	dates, needed := map[string]string{}, map[string]bool{}
	for _, f := range files {
		err := lines(s, f, tab, []string{"active", "moduleId", "referencedComponentId", "sourceEffectiveTime"}, func(r row) error {
			if r.get("active") != "1" {
				return nil
			}
			module, date := strings.Clone(r.get("moduleId")), strings.Clone(r.get("sourceEffectiveTime"))
			if _, err := sctid(module); err != nil {
				return err
			}
			if _, err := strconv.ParseUint(date, 10, 32); err != nil || len(date) != 8 {
				return errors.New("the date is not valid")
			}
			dates[module] = max(dates[module], date)
			if module != mapsModule {
				needed[strings.Clone(r.get("referencedComponentId"))] = true
			}
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	var top []string
	for module := range dates {
		if module != mapsModule && !needed[module] {
			top = append(top, module)
		}
	}
	slices.Sort(top)
	if len(top) != 1 {
		return "", fmt.Errorf("%w (possible editions: %s)", ask, strings.Join(top[:min(len(top), 20)], ", "))
	}
	return snomedURL + "/" + top[0] + "/version/" + dates[top[0]], nil
}

func sctid(s string) (uint64, error) {
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil || len(s) < 6 || len(s) > 18 || s[0] == '0' {
		return 0, errors.New("a SNOMED CT identifier is not valid")
	}
	return n, nil
}
