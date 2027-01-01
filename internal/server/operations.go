package server

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/openfmr/openfmr-terminology/internal/answer"
)

func parameters(list ...object) object {
	return object{"resourceType": "Parameters", "parameter": list}
}

// judgement is the answer about one code.
type judgement struct {
	yes     bool
	message string
	issues  []object
	facts   []object // what is known about the code
}

// judge says what a result means for the code that was asked about.
//
// The OpenFMR engine, and maybe others, take a "no" with an issue not-found or not-supported for "not
// known". Here a "no" is always certain, so it never has one of these.
func judge(t *answer.Tx, r answer.Result, c coding, inSet, abstract, asked, strict bool, languages []string) (judgement, error) {
	j := judgement{yes: r.Yes, message: r.Why}
	severity := "error"
	switch {
	case r.Yes && r.Concept.Abstract && asked && !abstract:
		j.yes, j.message = false, "this code only groups others"
		j.issues = append(j.issues, issue("error", "business-rule", "code-rule", j.message, c.place+"code"))
	case r.Yes && c.Display != "":
		// A wrong name does not make the code wrong, and it can be right in a translation that is not
		// loaded. So this is said, but the result stays.
		has, fits, err := t.HasName(r, c.Display, languages)
		if err != nil {
			return j, err
		}
		if fits {
			break
		}
		j.message = "the code is right, but the display is not one of its loaded names"
		if has {
			j.message = "the code is right, but the display is one of its names in another language"
		}
		if j.yes = !strict; j.yes {
			severity = "warning"
		}
		j.issues = append(j.issues, issue(severity, "invalid", "invalid-display", j.message, c.place+"display"))
	case !r.Yes:
		if inSet && r.Reason == answer.NoCode { // then it is also not in the value set
			j.issues = append(j.issues, issue("error", "code-invalid", answer.NotInSet, "this code is not in the value set", c.place+"code"))
		}
		j.issues = append(j.issues, issue("error", "code-invalid", r.Reason, j.message, c.place+"code"))
	}
	if !r.Yes && strings.HasPrefix(c.place, "CodeableConcept") {
		return j, nil // the answer is about all of its codes, and not about one
	}
	code, system := c.Code, c.System
	if r.Concept != nil {
		code, system = r.Concept.Code, r.Version.URL
	}
	j.facts = append(j.facts, object{"name": "code", "valueCode": code}, object{"name": "system", "valueUri": system})
	if r.Concept != nil {
		display, err := t.Display(r, languages)
		if err != nil {
			return j, err
		}
		if display != "" {
			j.facts = append(j.facts, object{"name": "display", "valueString": display})
		}
		if r.Concept.Inactive {
			j.facts = append(j.facts, object{"name": "inactive", "valueBoolean": true})
		}
		uri, err := t.URI(r)
		if err != nil {
			return j, err
		}
		if uri != "" {
			j.facts = append(j.facts, object{"name": "uri", "valueUri": uri})
		}
	}
	if r.Version.Version != "" {
		j.facts = append(j.facts, object{"name": "version", "valueString": r.Version.Version})
	}
	return j, nil
}

// answer makes the Parameters of $validate-code. concept is the CodeableConcept of the question, or nil.
func (j judgement) answer(concept json.RawMessage) object {
	list := []object{{"name": "result", "valueBoolean": j.yes}}
	list = append(list, j.facts...)
	if concept != nil {
		list = append(list, object{"name": "codeableConcept", "valueCodeableConcept": concept})
	}
	if j.message != "" {
		list = append(list, object{"name": "message", "valueString": j.message})
	}
	if len(j.issues) > 0 {
		list = append(list, object{"name": "issues", "resource": object{"resourceType": "OperationOutcome", "issue": j.issues}})
	}
	return parameters(list...)
}

// oneOf answers for a list of codes, of which one is enough. "No" needs a "no" for each of them.
func oneOf(t *answer.Tx, p params, codes []coding, inSet bool, ask func(coding) (answer.Result, error)) (object, error) {
	abstract, asked, err := p.boolean("abstract")
	if err != nil {
		return nil, err
	}
	// By default a wrong name is only mentioned. See judge.
	lenient, said, err := p.boolean("lenient-display-validation")
	if err != nil {
		return nil, err
	}
	strict := said && !lenient
	languages, err := p.languages()
	if err != nil {
		return nil, err
	}
	if err := p.supplements(t); err != nil {
		return nil, err
	}
	var no judgement
	var doubt error
	for i, c := range codes {
		r, err := ask(c)
		var problem *answer.Problem
		if errors.As(err, &problem) {
			doubt = err
			continue
		}
		if err != nil {
			return nil, err
		}
		j, err := judge(t, r, c, inSet, abstract, asked, strict, languages)
		if err != nil {
			return nil, err
		}
		if j.yes || len(codes) == 1 {
			return j.answer(p.concept), nil
		}
		// About several codes there is one message, but an issue for each.
		if i == 0 {
			no.message = j.message
		} else if no.message != j.message {
			no.message = "none of the codes is right"
		}
		no.issues = append(no.issues, j.issues...)
	}
	if doubt != nil {
		return nil, doubt
	}
	return no.answer(p.concept), nil
}

func validateCode(t *answer.Tx, p params) (any, error) {
	var address, version string
	if err := p.all(map[string]*string{"url": &address, "version": &version}); err != nil {
		return nil, err
	}
	codes, err := p.theCodes(address, version)
	if err != nil {
		return nil, err
	}
	return oneOf(t, p, codes, false, func(c coding) (answer.Result, error) {
		if c.System == "" {
			c.System = address
		}
		if c.System == "" {
			return answer.Result{}, bad("name the code system with url")
		}
		if address != "" && c.System != address {
			return answer.Result{Why: "the code is from another code system", Reason: answer.NoCode}, nil
		}
		return t.Exists(c.System, c.Version, c.Code)
	})
}

func validateInSet(t *answer.Tx, p params) (any, error) {
	var system, systemVersion string
	if err := p.all(map[string]*string{"system": &system, "systemVersion": &systemVersion}); err != nil {
		return nil, err
	}
	address, version, err := p.valueSet()
	if err != nil {
		return nil, err
	}
	codes, err := p.theCodes(system, systemVersion)
	if err != nil {
		return nil, err
	}
	return oneOf(t, p, codes, true, func(c coding) (answer.Result, error) {
		return t.Member(address, version, c.System, c.Version, c.Code)
	})
}

func subsumes(t *answer.Tx, p params) (any, error) {
	var system, version, a, b string
	if err := p.all(map[string]*string{"system": &system, "version": &version, "codeA": &a, "codeB": &b}); err != nil {
		return nil, err
	}
	p.used["codingA"], p.used["codingB"] = true, true
	if x, y := p.codings["codingA"], p.codings["codingB"]; len(x) == 1 && len(y) == 1 && a == "" && b == "" {
		if x[0].System != y[0].System || x[0].Version != y[0].Version || system != "" && system != x[0].System {
			return nil, bad("both codes must be from the same version of one code system")
		}
		system, a, b = x[0].System, x[0].Code, y[0].Code
		if version == "" {
			version = x[0].Version
		}
	} else if len(x)+len(y) > 0 {
		return nil, bad("give either codeA and codeB, or codingA and codingB")
	}
	if system == "" || a == "" || b == "" {
		return nil, bad("system and two codes are needed")
	}
	outcome, err := t.Subsumes(system, version, a, b)
	if err != nil {
		return nil, err
	}
	return parameters(object{"name": "outcome", "valueCode": outcome}), nil
}

func expand(t *answer.Tx, p params) (any, error) {
	address, version, err := p.valueSet()
	if err != nil {
		return nil, err
	}
	active, _, err := p.boolean("activeOnly")
	if err != nil {
		return nil, err
	}
	count, err := p.number("count", -1)
	if err != nil {
		return nil, err
	}
	offset, err := p.number("offset", 0)
	if err != nil {
		return nil, err
	}
	// The list is always flat, which FHIR allows in both cases.
	if _, _, err := p.boolean("excludeNested"); err != nil {
		return nil, err
	}
	names, _, err := p.boolean("includeDesignations")
	if err != nil {
		return nil, err
	}
	filter, err := p.one("filter")
	if err != nil {
		return nil, err
	}
	languages, err := p.languages()
	if err != nil {
		return nil, err
	}
	if err := p.supplements(t); err != nil {
		return nil, err
	}
	page, err := t.Expand(answer.Expansion{URL: address, Version: version, Offset: offset, Count: count, ActiveOnly: active, Filter: filter, Languages: languages, Names: names})
	if err != nil {
		return nil, err
	}
	codes, used := []object{}, []object{}
	versions := map[string]int{} // of each code system
	for _, v := range page.Versions {
		versions[v.URL]++
	}
	for _, c := range page.Codes {
		o := object{"system": c.System, "code": c.Code}
		if c.Version != "" && versions[c.System] > 1 { // else it is in used-codesystem
			o["version"] = c.Version
		}
		if c.Display != "" {
			o["display"] = c.Display
		}
		if c.Inactive {
			o["inactive"] = true
		}
		if c.Abstract {
			o["abstract"] = true
		}
		if len(c.Names) > 0 {
			var list []object
			for _, n := range c.Names {
				list = append(list, designation(n, c.System))
			}
			o["designation"] = list
		}
		if c.URI != "" {
			// R4 has no place for it, so this is how FHIR says it for R5.
			o["extension"] = []object{{"url": "http://hl7.org/fhir/5.0/StructureDefinition/extension-ValueSet.expansion.contains.property", "extension": []object{
				{"url": "code", "valueCode": "uri"}, {"url": "value", "valueString": c.URI}}}}
		}
		codes = append(codes, o)
	}
	for _, x := range []struct{ name, kind string }{{"activeOnly", "valueBoolean"}, {"count", "valueInteger"}, {"displayLanguage", "valueCode"},
		{"excludeNested", "valueBoolean"}, {"filter", "valueString"}, {"includeDesignations", "valueBoolean"}, {"offset", "valueInteger"}} {
		v, err := p.one(x.name)
		if err != nil {
			return nil, err
		}
		switch {
		case v == "":
		case x.kind == "valueBoolean":
			used = append(used, object{"name": x.name, x.kind: v == "true"})
		case x.kind == "valueInteger":
			n, err := p.number(x.name, 0)
			if err != nil {
				return nil, err
			}
			used = append(used, object{"name": x.name, x.kind: n})
		default:
			used = append(used, object{"name": x.name, x.kind: v})
		}
	}
	for _, v := range page.Versions {
		used = append(used, object{"name": "used-codesystem", "valueUri": strings.TrimSuffix(v.URL+"|"+v.Version, "|")})
	}
	for _, s := range page.Supplements {
		used = append(used, object{"name": "used-supplement", "valueUri": s})
	}
	x := object{"identifier": "urn:uuid:" + uuid(), "timestamp": time.Now().UTC().Format(time.RFC3339), "offset": offset}
	if page.Total >= 0 {
		x["total"] = page.Total
	}
	if len(codes) > 0 {
		x["contains"] = codes
	}
	if len(used) > 0 {
		x["parameter"] = used
	}
	if page.Open {
		x["extension"] = []object{{"url": "http://hl7.org/fhir/StructureDefinition/valueset-unclosed", "valueBoolean": true}}
	}
	o := object{"resourceType": "ValueSet", "url": page.URL, "status": cmp.Or(page.Status, "active"), "expansion": x}
	if page.Version != "" {
		o["version"] = page.Version
	}
	if page.Name != "" {
		o["name"] = page.Name
	}
	if page.Experimental != nil {
		o["experimental"] = *page.Experimental
	}
	if page.Title != "" {
		o["title"] = page.Title
	}
	return o, nil
}

// supplements reads which supplements must be used.
func (p params) supplements(t *answer.Tx) error {
	p.used["useSupplement"] = true
	if len(p.values["useSupplement"]) > 100 {
		return bad("the parameter useSupplement is there too often")
	}
	return t.Use(p.values["useSupplement"])
}

func (p params) languages() ([]string, error) {
	s, err := p.one("displayLanguage")
	if err != nil {
		return nil, err
	}
	return answer.Languages(s)
}

func designation(n answer.Name, system string) object {
	o := object{"value": n.Text}
	if n.Language != "" {
		o["language"] = n.Language
	}
	if n.Kind != "" {
		use := object{"code": n.Kind}
		if strings.Trim(n.Kind, "0123456789") == "" {
			use["system"] = system
		}
		o["use"] = use
	}
	return o
}

func lookup(t *answer.Tx, p params) (any, error) {
	var system, version string
	if err := p.all(map[string]*string{"system": &system, "version": &version}); err != nil {
		return nil, err
	}
	languages, err := p.languages()
	if err != nil {
		return nil, err
	}
	p.used["property"] = true
	if len(p.values["property"]) > 100 {
		return nil, bad("too many properties")
	}
	if len(p.codings["codeableConcept"]) > 0 {
		return nil, bad("give code and system, or coding")
	}
	codes, err := p.theCodes(system, version)
	if err != nil {
		return nil, err
	}
	c := codes[0]
	if c.System == "" {
		return nil, bad("name the code system with system")
	}
	if err := p.supplements(t); err != nil {
		return nil, err
	}
	d, err := t.Lookup(c.System, c.Version, c.Code, languages, p.values["property"])
	if err != nil {
		return nil, err
	}
	title, display := d.Version.Title, d.Display
	if title == "" {
		title = d.Version.URL
	}
	if display == "" {
		display = d.Concept.Code // FHIR wants a text, and there is none
	}
	list := []object{{"name": "name", "valueString": title}}
	if d.Version.Version != "" {
		list = append(list, object{"name": "version", "valueString": d.Version.Version})
	}
	list = append(list, object{"name": "display", "valueString": display}, object{"name": "code", "valueCode": d.Concept.Code},
		object{"name": "system", "valueUri": d.Version.URL}, object{"name": "abstract", "valueBoolean": d.Concept.Abstract})
	for _, n := range d.Names {
		x := designation(n, d.Version.URL)
		part := []object{}
		if v, ok := x["language"]; ok {
			part = append(part, object{"name": "language", "valueCode": v})
		}
		if v, ok := x["use"]; ok {
			part = append(part, object{"name": "use", "valueCoding": v})
		}
		if n.Source != "" {
			part = append(part, object{"name": "source", "valueCanonical": n.Source})
		}
		list = append(list, object{"name": "designation", "part": append(part, object{"name": "value", "valueString": n.Text})})
	}
	for _, s := range d.Supplements {
		list = append(list, object{"name": "used-supplement", "valueCanonical": s})
	}
	var group []object
	for i, x := range d.Properties {
		part := property(x)
		if x.Group == 0 {
			list = append(list, object{"name": "property", "part": part})
			continue
		}
		group = append(group, object{"name": "subproperty", "part": part})
		if i+1 == len(d.Properties) || d.Properties[i+1].Group != x.Group {
			list = append(list, object{"name": "property", "part": append([]object{{"name": "code", "valueCode": "609096000"}}, group...)})
			group = nil
		}
	}
	return parameters(list...), nil
}

func property(x answer.Property) []object {
	value := object{"name": "value"}
	switch x.Kind {
	case "code":
		value["valueCode"] = x.Value
	case "boolean", "integer", "decimal", "coding":
		if !json.Valid([]byte(x.Value)) { // such as a number written in a way that JSON does not allow
			value["valueString"] = x.Value
			break
		}
		value["value"+strings.ToUpper(x.Kind[:1])+x.Kind[1:]] = json.RawMessage(x.Value)
	case "dateTime":
		value["valueDateTime"] = x.Value
	default:
		value["valueString"] = x.Value
	}
	part := []object{{"name": "code", "valueCode": x.Code}, value}
	if x.Display != "" {
		part = append(part, object{"name": "description", "valueString": x.Display})
	}
	return part
}

func uuid() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func codeSystem(v answer.Version) object {
	o := object{"resourceType": "CodeSystem", "id": strconv.Itoa(int(v.ID)), "url": v.URL, "status": "active", "content": v.Content, "count": v.Concepts}
	for name, text := range map[string]string{"version": v.Version, "title": v.Title, "language": v.Language, "copyright": v.Notice, "hierarchyMeaning": v.Hierarchy} {
		if text != "" {
			o[name] = text
		}
	}
	if v.CaseSensitive != nil {
		o["caseSensitive"] = *v.CaseSensitive
	}
	return o
}

// elements keeps only what _elements asks for. A list of whole value sets can be very large.
func elements(o object, names string) object {
	if names == "" {
		return o
	}
	short := object{"meta": object{"tag": []object{{"system": "http://terminology.hl7.org/CodeSystem/v3-ObservationValue", "code": "SUBSETTED"}}}}
	for name := range strings.SplitSeq(names+",resourceType,id,status,content", ",") {
		if v, ok := o[name]; ok {
			short[name] = v
		}
	}
	return short
}

const maxFound = 100

type query struct {
	id, url, version, elements string
	offset, count              int
}

func (p params) query() (q query, err error) {
	if err = p.all(map[string]*string{"_id": &q.id, "url": &q.url, "version": &q.version, "_elements": &q.elements}); err != nil {
		return
	}
	if q.offset, err = p.number("_offset", 0); err != nil {
		return
	}
	q.count, err = p.number("_count", 20)
	q.count = min(q.count, maxFound)
	return
}

func (p params) bundle(typ string, q query, found []object, more bool) object {
	entries := []object{}
	for _, o := range found {
		e := object{"resource": elements(o, q.elements), "search": object{"mode": "match"}}
		entries = append(entries, e)
	}
	self := url.Values{}
	for name, v := range p.values {
		self[name] = v
	}
	links := []object{{"relation": "self", "url": link(typ, self)}}
	if more && q.count > 0 {
		self.Set("_offset", strconv.Itoa(q.offset+q.count))
		links = append(links, object{"relation": "next", "url": link(typ, self)})
	}
	b := object{"resourceType": "Bundle", "type": "searchset", "link": links}
	if len(entries) > 0 {
		b["entry"] = entries
	}
	return b
}

func link(typ string, v url.Values) string {
	if len(v) == 0 {
		return typ
	}
	return typ + "?" + v.Encode()
}

func searchCodeSystems(t *answer.Tx, p params) (any, error) {
	q, err := p.query()
	if err != nil {
		return nil, err
	}
	all, err := t.Versions(q.url)
	if err != nil {
		return nil, err
	}
	var found []object
	for _, v := range all {
		if (q.id == "" || q.id == strconv.Itoa(int(v.ID))) && (q.version == "" || q.version == v.Version) {
			found = append(found, codeSystem(v))
		}
	}
	from := min(q.offset, len(found))
	to := min(from+q.count, len(found))
	b := p.bundle("CodeSystem", q, found[from:to], to < len(found))
	b["total"] = len(found)
	return b, nil
}

func readCodeSystem(t *answer.Tx, p params) (any, error) {
	all, err := t.Versions("")
	if err != nil {
		return nil, err
	}
	for _, v := range all {
		if strconv.Itoa(int(v.ID)) == p.id {
			return codeSystem(v), nil
		}
	}
	return nil, &answer.Problem{Status: 404, Code: "not-found", Text: "there is no such code system"}
}

func body(r answer.Resource) object {
	o := object{}
	for name, raw := range r.Body {
		o[name] = json.RawMessage(raw)
	}
	delete(o, "id")
	if r.ID != "" {
		o["id"] = r.ID
	}
	return o
}

// search finds value sets or maps.
func search(kind string) handler {
	return func(t *answer.Tx, p params) (any, error) {
		q, err := p.query()
		if err != nil {
			return nil, err
		}
		list, more, err := t.Resources(kind, q.id, q.url, q.version, q.offset, q.count)
		if err != nil {
			return nil, err
		}
		var found []object
		for _, r := range list {
			found = append(found, body(r))
		}
		return p.bundle(kind, q, found, more), nil
	}
}

func readOne(kind string) handler {
	return func(t *answer.Tx, p params) (any, error) {
		list, _, err := t.Resources(kind, p.id, "", "", 0, 1)
		if err != nil {
			return nil, err
		}
		if len(list) == 0 {
			return nil, &answer.Problem{Status: 404, Code: "not-found", Text: "there is no such " + kind}
		}
		return body(list[0]), nil
	}
}

const guide = "https://github.com/openfmr/openfmr-terminology/blob/main/docs/guide.md"

func (s *Server) metadata(w http.ResponseWriter, r *http.Request) {
	p, err := read(w, r)
	if err == nil {
		err = p.format(w, r)
	}
	if err != nil {
		s.failed(w, r, err)
		return
	}
	software := object{"name": "OpenFMR Terminology", "version": s.Release}
	date := s.started.UTC().Format(time.RFC3339)
	if r.URL.Query().Get("mode") == "terminology" {
		write(w, 200, object{"resourceType": "TerminologyCapabilities", "status": "active", "date": date, "kind": "instance",
			"software": software, "implementation": object{"description": "OpenFMR Terminology. Its limits: " + guide},
			"expansion": object{"hierarchical": false, "paging": true, "incomplete": false, "parameter": []object{{"name": "url"}, {"name": "valueSetVersion"}, {"name": "count"}, {"name": "offset"}, {"name": "activeOnly"}, {"name": "filter"}, {"name": "displayLanguage"}, {"name": "includeDesignations"}, {"name": "excludeNested"}, {"name": "useSupplement"},
				{"name": "system-version"}, {"name": "force-system-version"}, {"name": "check-system-version"}, {"name": "tx-resource"}, {"name": "valueSet"}}},
			"validateCode": object{"translations": true}, "translation": object{"needsMap": false}})
		return
	}
	operation := func(typ, name string) object {
		return object{"name": name, "definition": "http://hl7.org/fhir/OperationDefinition/" + typ + "-" + name}
	}
	resource := func(typ string, operations ...object) object {
		return object{"type": typ, "interaction": []object{{"code": "read"}, {"code": "search-type"}},
			"searchParam": []object{{"name": "url", "type": "uri"}, {"name": "version", "type": "token"}, {"name": "_id", "type": "token"}}, "operation": operations}
	}
	rest := object{"mode": "server", "resource": []object{
		resource("CodeSystem", operation("CodeSystem", "validate-code"), operation("CodeSystem", "lookup"), operation("CodeSystem", "subsumes")),
		resource("ValueSet", operation("ValueSet", "validate-code"), operation("ValueSet", "expand")),
		resource("ConceptMap", operation("ConceptMap", "translate")),
	}}
	if s.Closures != nil {
		rest["operation"] = []object{operation("ConceptMap", "closure")}
	}
	write(w, 200, object{"resourceType": "CapabilityStatement", "status": "active", "date": date, "kind": "instance", "fhirVersion": "4.0.1",
		"format": []string{"application/fhir+json", "application/fhir+xml"}, "software": software,
		"extension": []object{{"url": "http://hl7.org/fhir/uv/application-feature/StructureDefinition/feature", "extension": []object{
			{"url": "definition", "valueCanonical": "http://hl7.org/fhir/uv/tx-ecosystem/FeatureDefinition/CodeSystemAsParameter"}, {"url": "value", "valueBoolean": true}}}},
		"implementation": object{"description": "OpenFMR Terminology. Its limits: " + guide},
		"rest":           []object{rest}})
}
