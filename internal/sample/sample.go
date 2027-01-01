// Package sample makes up releases in the formats of the publishers, for tests and for trying things
// out. Nothing in them is real, except the few identifiers that the formats themselves need.
package sample

import (
	"bufio"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
)

const (
	core  = "900000000000207008"
	model = "900000000000012004"
	root  = "138875005"
	isA   = "116680003"
	us    = "900000000000509007"
	gb    = "900000000000508004"
	site  = "363698007"
)

// ID makes the identifier of a made-up concept (kind 10), name (11) or relationship (12), in a
// namespace that is not given out, and with a right check digit.
func ID(n int, kind string) string {
	s := fmt.Sprintf("%d9999999%s", n+1, kind)
	return s + string(rune('0'+verhoeff(s)))
}

// SNOMED describes a made-up release.
type SNOMED struct {
	Concepts int
	Date     string // such as 20260101
	Extra    int    // more concepts at the end, to have a newer release
	Circle   bool   // three concepts are each above the other
	Outside  bool   // one relationship leads out of the release
	Rules    bool   // with rules for codes that are made of several codes, see [SNOMED.rules]
	Maps     bool   // with maps to and from other code systems, and what to use for old concepts
}

var words = strings.Fields("amber basal coral distal ember fallow gentle hollow inner jagged kindled lateral muted narrow outer pallid quiet rugged silent tender upper vivid woven yonder")

// Write writes the release into a folder.
func (s SNOMED) Write(dir string) (err error) {
	r := rand.New(rand.NewPCG(7, 7))
	files := map[string]*bufio.Writer{}
	var open []*os.File
	defer func() {
		for name, w := range files {
			if e := w.Flush(); err == nil && e != nil {
				err = fmt.Errorf("%s: %w", name, e)
			}
		}
		for _, f := range open {
			if e := f.Close(); err == nil {
				err = e
			}
		}
	}()
	line := func(file string, cols ...any) {
		for i, c := range cols {
			if i > 0 {
				files[file].WriteByte('\t')
			}
			fmt.Fprint(files[file], c)
		}
		files[file].WriteString("\r\n")
	}
	const refset = "id\teffectiveTime\tactive\tmoduleId\trefsetId\treferencedComponentId"
	for _, f := range [][3]string{
		{"concept", "Terminology/sct2_Concept_Snapshot_XX1000999", "id\teffectiveTime\tactive\tmoduleId\tdefinitionStatusId"},
		{"en", "Terminology/sct2_Description_Snapshot-en_XX1000999", "id\teffectiveTime\tactive\tmoduleId\tconceptId\tlanguageCode\ttypeId\tterm\tcaseSignificanceId"},
		{"es", "Terminology/sct2_Description_Snapshot-es_XX1000999", "id\teffectiveTime\tactive\tmoduleId\tconceptId\tlanguageCode\ttypeId\tterm\tcaseSignificanceId"},
		{"relation", "Terminology/sct2_Relationship_Snapshot_XX1000999", "id\teffectiveTime\tactive\tmoduleId\tsourceId\tdestinationId\trelationshipGroup\ttypeId\tcharacteristicTypeId\tmodifierId"},
		{"value", "Terminology/sct2_RelationshipConcreteValues_Snapshot_XX1000999", "id\teffectiveTime\tactive\tmoduleId\tsourceId\tvalue\trelationshipGroup\ttypeId\tcharacteristicTypeId\tmodifierId"},
		{"language", "Refset/Language/der2_cRefset_LanguageSnapshot-en_XX1000999", refset + "\tacceptabilityId"},
		{"simple", "Refset/Content/der2_Refset_SimpleSnapshot_XX1000999", refset},
		{"module", "Refset/Metadata/der2_ssRefset_ModuleDependencySnapshot_XX1000999", refset + "\tsourceEffectiveTime\ttargetEffectiveTime"},
	} {
		name := filepath.Join(dir, "Snapshot", filepath.FromSlash(f[1])+"_"+s.Date+".txt")
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		file, err := os.Create(name)
		if err != nil {
			return err
		}
		open = append(open, file)
		files[f[0]] = bufio.NewWriterSize(file, 1<<16)
		files[f[0]].WriteString(f[2] + "\r\n")
	}

	names, relations, members := 0, 0, 0
	term := func(code, file, language, kind, text string, sets ...string) {
		id := ID(names, "11")
		names++
		line(file, id, s.Date, 1, core, code, language, kind, text, "900000000000448009")
		for i, set := range sets {
			use := "900000000000548007"
			if i == 1 && kind == "900000000000013009" && names%5 == 0 {
				use = "900000000000549004"
			}
			members++
			line("language", fmt.Sprintf("00000000-0000-4000-8000-%012d", members), s.Date, 1, core, set, id, use)
		}
	}
	concept := func(code string, active int, text, tag string) {
		line("concept", code, s.Date, active, core, "900000000000074008")
		term(code, "en", "en", "900000000000003001", text+" ("+tag+")", us, gb)
		term(code, "en", "en", "900000000000013009", text, us, gb)
	}
	relate := func(from, kind, to string, group int) {
		line("relation", ID(relations, "12"), s.Date, 1, core, from, to, group, kind, "900000000000011006", "900000000000451002")
		relations++
	}
	concept(root, 1, "Made-up root", "root")
	for _, c := range [][2]string{{isA, "Is a"}, {site, "Made-up site"}, {core, "Made-up core module"}, {model, "Made-up model module"}, {us, "Made-up English A"}, {gb, "Made-up English B"}} {
		concept(c[0], 1, c[1], "metadata")
		relate(c[0], isA, root, 0)
	}
	for i := range s.Concepts + s.Extra {
		code := ID(i, "10")
		active := 1
		if i%50 == 49 {
			active = 0
		}
		text := fmt.Sprintf("Made-up %s %s finding %d", words[r.IntN(len(words))], words[r.IntN(len(words))], i)
		concept(code, active, text, "finding")
		if i%3 == 0 {
			term(code, "es", "es", "900000000000013009", fmt.Sprintf("Hallazgo inventado número %d", i), ID(90_000_000, "10"))
		}
		if active == 0 {
			continue
		}
		if i < 20 {
			relate(code, isA, root, 0)
			continue
		}
		// Like a real hierarchy: about 5 to 10 steps deep, and some codes with several parents.
		for p := range 1 + r.IntN(3)/2 + r.IntN(4)/3 {
			up := i / (4 + p + r.IntN(8))
			for up%50 == 49 {
				up--
			}
			relate(code, isA, ID(up, "10"), 0)
		}
		if i%2 == 0 {
			relate(code, site, ID(i%20, "10"), 1)
		}
		if i%100 == 0 {
			line("value", ID(relations, "12"), s.Date, 1, core, code, "#5.5", 1, site, "900000000000011006", "900000000000451002")
			relations++
		}
		if i%10 == 0 {
			members++
			line("simple", fmt.Sprintf("00000000-0000-4000-8000-%012d", members), s.Date, 1, core, ID(0, "10"), code)
		}
	}
	if s.Circle {
		relate(ID(1, "10"), isA, ID(2, "10"), 0)
		relate(ID(2, "10"), isA, ID(3, "10"), 0)
		relate(ID(3, "10"), isA, ID(1, "10"), 0)
	}
	if s.Outside {
		relate(ID(4, "10"), isA, ID(99_999_999, "10"), 0)
	}
	if s.Maps {
		concept(History, 1, "Made-up history", "metadata")
		relate(History, isA, root, 0)
		relate(SameAs, isA, History, 0)
		relate(WasA, isA, History, 0)
		if err := s.maps(dir, refset, func(code string) { concept(code, 1, "Made-up map "+code, "metadata") }); err != nil {
			return err
		}
	}
	if s.Rules {
		for _, c := range []string{Attributes, Side, Strength} {
			concept(c, 1, "Made-up "+map[string]string{Attributes: "attribute", Side: "side", Strength: "strength"}[c], "attribute")
		}
		relate(Attributes, isA, root, 0)
		for _, c := range []string{site, Side, Strength} {
			relate(c, isA, Attributes, 0)
		}
		if err := s.rules(dir, refset); err != nil {
			return err
		}
	}
	line("module", "00000000-0000-4000-9000-000000000001", s.Date, 1, core, "900000000000534007", model, s.Date, s.Date)
	return nil
}

// Attributes is above all attributes. Side and Strength are made-up ones.
const Attributes = "410662002"

var Site, Side, Strength = site, ID(80_000_004, "10"), ID(80_000_005, "10")

// rules writes what the attributes are for. Site is in groups and has any made-up finding, Side is never
// in a group and only once, and Strength has a number above 0. Site is for
// what is under 4, Side for what is under 1, and Strength for the members of 0.
func (s SNOMED) rules(dir, head string) error {
	const mandatory, optional, all, before, after = "723597001", "723598006", "723596005", "723594008", "723595009"
	first, second := ID(4, "10"), ID(1, "10")
	any := "<< " + root + " |Made-up root|"
	for name, f := range map[string]struct {
		set, columns string
		rows         [][]string
	}{
		"cissccRefset_MRCMAttributeDomain": {"723561005", "domainId\tgrouped\tattributeCardinality\tattributeInGroupCardinality\truleStrengthId\tcontentTypeId", [][]string{
			{site, first, "1", "0..*", "0..1", mandatory, all}, {Strength, ID(0, "10"), "1", "0..*", "0..1", mandatory, all},
			{Side, second, "0", "0..1", "0..1", mandatory, all}, {Side, ID(2, "10"), "0", "0..1", "0..0", optional, all}}},
		"ssccRefset_MRCMAttributeRange": {"723562003", "rangeConstraint\tattributeRule\truleStrengthId\tcontentTypeId", [][]string{
			{site, any, "", mandatory, after}, {site, "< " + ID(19, "10"), "", mandatory, before},
			{Side, "<< " + ID(3, "10") + " OR << " + ID(99_999_998, "10"), "", mandatory, all}, {Strength, "dec(>#0..)", "", mandatory, all}}},
	} {
		text := head + "\t" + f.columns + "\r\n"
		for i, r := range f.rows {
			text += fmt.Sprintf("00000000-0000-4000-9000-%s%03d\t%s\t1\t%s\t%s\t%s\r\n", f.set, i, s.Date, core, f.set, strings.Join(r, "\t"))
		}
		file := filepath.Join(dir, "Snapshot", "Refset", "Metadata", "der2_"+name+"Snapshot_XX1000999_"+s.Date+".txt")
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// The reference sets of the maps. The first is above the next two, which are what SNOMED CT itself uses for old concepts.
const (
	History = "900000000000522004"
	SameAs  = "900000000000527005"
	WasA    = "900000000000528000"
)

// MapTo, MapFrom and MapRules are made-up maps.
var MapTo, MapFrom, MapRules = ID(80_000_001, "10"), ID(80_000_002, "10"), ID(80_000_003, "10")

func (s SNOMED) maps(dir, head string, concept func(string)) error {
	for _, c := range []string{SameAs, WasA, MapTo, MapFrom, MapRules} {
		concept(c)
	}
	n := 0
	for name, f := range map[string]struct {
		columns string
		rows    [][]string
	}{
		"cRefset_Association":   {"targetComponentId", [][]string{{SameAs, ID(49, "10"), ID(48, "10")}, {WasA, ID(49, "10"), ID(20, "10")}}},
		"sRefset_SimpleMapFrom": {"mapTarget", [][]string{{MapTo, ID(5, "10"), "ZZ10"}, {MapTo, ID(6, "10"), "ZZ10"}, {MapTo, ID(7, "10"), "ZZ11"}}},
		"sRefset_SimpleMapTo":   {"mapSource", [][]string{{MapFrom, ID(8, "10"), "old-8"}}},
		"iisssccRefset_ExtendedMap": {"mapGroup\tmapPriority\tmapRule\tmapAdvice\tmapTarget\tcorrelationId\tmapCategoryId",
			[][]string{{MapRules, ID(5, "10"), "1", "1", "IFA 248152002 | Female |", "Made up", "ZZ10", "447561005", "447637006"}}},
	} {
		text := head + "\t" + f.columns + "\r\n"
		for _, r := range f.rows {
			n++
			text += fmt.Sprintf("00000000-0000-4000-9000-%012d\t%s\t1\t%s\t%s\r\n", 1000+n, s.Date, core, strings.Join(r, "\t"))
		}
		file := filepath.Join(dir, "Snapshot", "Refset", "Map", "der2_"+name+"Snapshot_XX1000999_"+s.Date+".txt")
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// Small writes one small made-up release in each of the other formats, and returns their names.
func Small(dir string) error {
	for name, text := range map[string]string{
		"loinc/LoincTable/Loinc.csv": `"LOINC_NUM","COMPONENT","PROPERTY","TIME_ASPCT","SYSTEM","SCALE_TYP","METHOD_TYP","CLASS","STATUS","CONSUMER_NAME","CLASSTYPE","ORDER_OBS","SHORTNAME","EXTERNAL_COPYRIGHT_NOTICE","LONG_COMMON_NAME"
"99901-1","Madeupin","MCnc","Pt","Ser","Qn","","CHEM","ACTIVE","Madeupin, Blood","1","Both","Madeupin SerPl-mCnc","","Madeupin [Mass/volume] in Serum"
"99902-9","Madeupin","MCnc","Pt","Urine","Qn","","CHEM","ACTIVE","","1","Both","Madeupin Ur-mCnc","Made-up notice of someone else","Madeupin, ""free"" [Mass/volume] in Urine"
"99903-7","Oldin","MCnc","Pt","Ser","Qn","","CHEM","DEPRECATED","","1","","Oldin","","Deprecated Oldin in Serum"
`,
		"loinc/AccessoryFiles/PartFile/Part.csv": `"PartNumber","PartTypeName","PartName","PartDisplayName","Status"
"LP999001-1","COMPONENT","Madeupin","Madeupin","ACTIVE"
`,
		"loinc/AccessoryFiles/AnswerFile/AnswerList.csv": `"AnswerListId","AnswerListName","AnswerListOID","ExtDefinedYN","AnswerStringId","LocalAnswerCode","SequenceNumber","DisplayText"
"LL9991-1","Made-up yes or no","","N","LA99901-1","1","1","Made-up yes"
"LL9991-1","Made-up yes or no","","N","LA99902-9","2","2","Made-up no"
"LL9992-9","Made-up answers from elsewhere","","Y","","","",""
`,
		"loinc/AccessoryFiles/ComponentHierarchyBySystem/ComponentHierarchyBySystem.csv": `"PATH_TO_ROOT","SEQUENCE","IMMEDIATE_PARENT","CODE","CODE_TEXT"
"","1","","LP999000-3","Made-up laboratory"
"LP999000-3","1","LP999000-3","LP999001-1","Madeupin"
"LP999000-3.LP999001-1","1","LP999001-1","99901-1","Madeupin Ser-mCnc"
"LP999000-3.LP999001-1","2","LP999001-1","99902-9","Madeupin Ur-mCnc"
`,
		"loinc/AccessoryFiles/LinguisticVariants/esES12LinguisticVariant.csv": `"LOINC_NUM","COMPONENT","LONG_COMMON_NAME","SHORTNAME","LinguisticVariantDisplayName"
"99901-1","Inventina","Inventina en suero","",""
`,
		"icd11/SimpleTabulation-ICD-11-MMS-en.txt": "\uFEFFFoundation URI\tLinearization URI\tCode\tBlockId\tTitle\tClassKind\tDepthInKind\tIsResidual\tChapterNo\tBrowserLink\tisLeaf\tParent\tVersion:2026 Jan 17 - 05:30 UTC\r\n" +
			icd11("9990001", "", "", "Made-up diseases", "Chapter", "99", "") +
			icd11("9990002", "", "BlockL1-ZZ1", "- Made-up \"\"quiet\"\" diseases", "Block", "99", "9990001") +
			icd11("9990003", "ZZ10", "", "- - Made-up fever", "Category", "99", "9990002") +
			icd11("9990004", "ZZ10.0", "", "- - - Made-up fever, mild", "Category", "99", "9990003") +
			icd11("", "ZZ10.Z", "", "- - - Made-up fever, unspecified", "Category", "99", "9990003") +
			icd11("9990005", "ZZ11", "", "- - Made-up cough", "Category", "99", "9990002") +
			icd11("9990006", "", "", "- Made-up questionnaire", "Block", "99", "9990001"),
		"icd10/madeup.xml": `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE ClaML SYSTEM "ClaML.dtd">
<ClaML version="2.0.0">
<Title name="MADEUP" date="2026-01-01" version="2026">Made-up classification</Title>
<Modifier code="S9_4"><SubClass code=".0"/><SubClass code=".1"/></Modifier>
<ModifierClass modifier="S9_4" code=".0"><SuperClass code="S9_4"/><Rubric kind="preferred"><Label xml:lang="en">With made-up trouble</Label></Rubric></ModifierClass>
<Class code="XX" kind="chapter"><SubClass code="Z90-Z99"/><Rubric kind="preferred"><Label xml:lang="en">Made-up diseases</Label></Rubric></Class>
<Class code="Z90-Z99" kind="block"><SuperClass code="XX"/><SubClass code="Z98"/><SubClass code="Z99"/><Rubric kind="preferred"><Label xml:lang="en">Made-up fevers</Label></Rubric></Class>
<Class code="Z98" kind="category" usage="dagger"><SuperClass code="Z90-Z99"/><SubClass code="Z98.0"/><Rubric kind="preferred"><Label xml:lang="en">Made-up fever <Reference>Z99</Reference></Label></Rubric><Rubric kind="inclusion"><Label xml:lang="en"><Fragment type="list">fever:</Fragment><Fragment type="list">quiet &amp; made up</Fragment></Label></Rubric></Class>
<Class code="Z98.0" kind="category"><SuperClass code="Z98"/><Rubric kind="preferred"><Label xml:lang="en">Mild made-up fever</Label></Rubric></Class>
<Class code="Z99" kind="category"><Meta name="madeUp" value="yes"/><SuperClass code="Z90-Z99"/><ModifiedBy code="S9_4"/><Rubric kind="preferred"><Label xml:lang="en">Changing made-up fever</Label></Rubric></Class>
</ClaML>
`,
		"csv/codes.csv":             "code,text,up,use\nA,Made-up animal,,yes\nB,\"Made-up bird, small\",A,yes\nC,Made-up cat,A,yes\nX,Not wanted,A,no\n",
		"fhir/package/package.json": `{"name": "made.up", "version": "1.0.0"}`,
		"fhir/package/CodeSystem-colours.json": `{"resourceType": "CodeSystem", "url": "http://example.org/colours", "version": "1", "name": "Colours", "status": "active", "content": "complete", "caseSensitive": true, "copyright": "Made up",
 "property": [{"code": "wavelength", "type": "integer"}, {"code": "notSelectable", "uri": "http://hl7.org/fhir/concept-properties#notSelectable", "type": "boolean"}],
 "concept": [{"code": "colour", "display": "Colour", "property": [{"code": "notSelectable", "valueBoolean": true}], "concept": [
  {"code": "red", "display": "Red", "definition": "Made-up red", "designation": [{"language": "es", "value": "Rojo"}], "property": [{"code": "wavelength", "valueInteger": 700}]},
  {"code": "blue", "display": "Blue"}]}]}`,
		"fhir/package/CodeSystem-parts.json":        `{"resourceType": "CodeSystem", "url": "http://example.org/parts", "status": "active", "content": "fragment", "hierarchyMeaning": "part-of", "concept": [{"code": "car", "concept": [{"code": "wheel"}]}]}`,
		"fhir/package/ValueSet-colours.json":        `{"resourceType": "ValueSet", "url": "http://example.org/vs/colours", "version": "1", "status": "active", "compose": {"include": [{"system": "http://example.org/colours"}]}}`,
		"fhir/package/StructureDefinition-any.json": `{"resourceType": "StructureDefinition", "url": "http://example.org/any"}`,
	} {
		name = filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func icd11(id, code, block, title, kind, chapter, up string) string {
	foundation, link := "", "http://id.who.int/icd/release/11/mms/"+id
	if id != "" {
		foundation = "http://id.who.int/icd/entity/" + id
	} else {
		link += up + "/unspecified"
	}
	if up != "" {
		up = "http://id.who.int/icd/entity/" + up
	}
	return strings.Join([]string{foundation, link, code, block, `"` + title + `"`, kind, "1", "False", chapter, `"=hyperlink(""https://example.org"",""browser"")"`, "False", up}, "\t") + "\r\n"
}

var (
	multiply = [10][10]int{{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, {1, 2, 3, 4, 0, 6, 7, 8, 9, 5}, {2, 3, 4, 0, 1, 7, 8, 9, 5, 6}, {3, 4, 0, 1, 2, 8, 9, 5, 6, 7}, {4, 0, 1, 2, 3, 9, 5, 6, 7, 8}, {5, 9, 8, 7, 6, 0, 4, 3, 2, 1}, {6, 5, 9, 8, 7, 1, 0, 4, 3, 2}, {7, 6, 5, 9, 8, 2, 1, 0, 4, 3}, {8, 7, 6, 5, 9, 3, 2, 1, 0, 4}, {9, 8, 7, 6, 5, 4, 3, 2, 1, 0}}
	permute  = [8][10]int{{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, {1, 5, 7, 6, 2, 8, 3, 0, 9, 4}, {5, 8, 0, 3, 7, 9, 6, 1, 4, 2}, {8, 9, 1, 6, 0, 4, 3, 5, 2, 7}, {9, 4, 5, 3, 1, 2, 6, 8, 7, 0}, {4, 2, 8, 6, 5, 7, 3, 9, 0, 1}, {2, 7, 9, 3, 8, 0, 6, 4, 1, 5}, {7, 0, 4, 6, 9, 1, 3, 2, 5, 8}}
	inverse  = [10]int{0, 4, 3, 2, 1, 5, 6, 7, 8, 9}
)

func verhoeff(s string) int {
	c := 0
	for i := range len(s) {
		c = multiply[c][permute[(i+1)%8][s[len(s)-1-i]-'0']]
	}
	return inverse[c]
}
