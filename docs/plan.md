# Plan

1. **Done: storage and loading.** SNOMED CT (RF2), LOINC, ICD-11, ICD-10 (ClaML), CSV and FHIR packages.
2. **Done: the questions of the OpenFMR engine.** `$validate-code`, `$subsumes`, searching for a `CodeSystem` or `ValueSet`, and listing value sets with `$expand`, without search.
3. **Done: `$lookup`, and searching** in `$expand` by the start of words in several languages.
4. **Done: ECL for SNOMED CT:** `<`, `<<`, `<!`, `>`, `>>`, `>!`, `^`, `*`, `AND`, `OR`, `MINUS` and refinements. Then nearly all the rest, except filters on members and on old names.
5. **Done: `$translate`**, with ConceptMaps, simple SNOMED CT maps, and what SNOMED CT says about old concepts.
6. **Done: an admin page** with uploads and a login, [a guide](guide.md), and [a program that measures](measure.md) speed, memory and disk.

7. **Started: [the HL7 terminology tests](hl7-tests.md).** Definitions in the question and supplements work.

8. **Done: codes of SNOMED CT that are made of several codes**, checked with the rules of the release. Listing them, and those of ICD-11, are not supported yet.
9. **Done: `$closure`**, which lets another program keep its own table of what is under what.
10. **Done: syndication.** `feed` lists the releases that a publisher offers, and loads one, also on the admin page.
11. **Done: SNOMED CT extensions**, loaded together with the edition that they build on.

12. **Done: XML**, for questions, answers and files to load.

Later: R5.

Not planned: authoring, description logic, a general FHIR server, and hosting anyone's code systems.
