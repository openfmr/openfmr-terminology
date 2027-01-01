// Command make writes definitions.txt from the package hl7.fhir.r4.core, which HL7 publishes under CC0:
//
//	go run ./internal/fhirxml/make FOLDER/package > internal/fhirxml/definitions.txt
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

type definition struct {
	Type, Kind, Derivation, BaseDefinition string
	Snapshot                               struct {
		Element []struct {
			Path, Max, ContentReference string
			Type                        []struct{ Code string }
		}
	}
}

func main() {
	all := map[string]definition{}
	files, _ := filepath.Glob(filepath.Join(os.Args[1], "StructureDefinition-*.json"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			panic(err)
		}
		var d definition
		if err := json.Unmarshal(b, &d); err != nil {
			panic(err)
		}
		if d.Kind != "logical" && d.Kind != "primitive-type" && d.Derivation != "constraint" {
			all[d.Type] = d
		}
	}
	var open string // the types of a value that can be anything
	for _, e := range all["Extension"].Snapshot.Element {
		if e.Path == "Extension.value[x]" {
			for _, t := range e.Type {
				open += "|" + t.Code
			}
		}
	}
	fmt.Println("# Made by internal/fhirxml/make from the package hl7.fhir.r4.core 4.0.1 of HL7 (CC0). Do not edit.")
	fmt.Println("* " + open[1:])
	var names []string
	for name := range all {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		d := all[name]
		own := map[string][]string{} // the lines of each type
		order := []string{name}
		own[name] = []string{"@" + name + " " + path.Base(d.BaseDefinition)}
		has := map[string]bool{}
		for _, e := range all[path.Base(d.BaseDefinition)].Snapshot.Element {
			_, field, _ := strings.Cut(e.Path, ".")
			has[field] = true
		}
		for _, e := range d.Snapshot.Element[1:] {
			cut := strings.LastIndex(e.Path, ".")
			up, field := e.Path[:cut], e.Path[cut+1:]
			if up == name && has[field] || up != name && (field == "id" || field == "extension" || field == "modifierExtension") {
				continue
			}
			var types []string
			for _, t := range e.Type {
				types = append(types, strings.TrimPrefix(t.Code, "http://hl7.org/fhirpath/System."))
			}
			kind := strings.Join(types, "|")
			switch {
			case e.ContentReference != "":
				kind = strings.TrimPrefix(e.ContentReference, "#")
			case kind == "BackboneElement" || kind == "Element" && name != "Element":
				own[e.Path] = []string{"@" + e.Path + " " + kind}
				order = append(order, e.Path)
				kind = e.Path
			case "|"+kind == open:
				kind = "*"
			}
			line := field + " " + kind
			if e.Max != "1" {
				line += " *"
			}
			own[up] = append(own[up], line)
		}
		for _, o := range order {
			fmt.Println(strings.Join(own[o], "\n"))
		}
	}
}
