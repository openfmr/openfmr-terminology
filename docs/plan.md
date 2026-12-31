# Plan

1. **Done: storage and loading.** SNOMED CT (RF2), LOINC, ICD-11, ICD-10 (ClaML), CSV and FHIR packages.
2. The questions of the OpenFMR engine: `$validate-code`, `$subsumes`, and searching for a `CodeSystem` or `ValueSet`.
3. `$expand`, `$lookup`, and searching by the start of words in several languages.
4. ECL for SNOMED CT: `<`, `<<`, `<!`, `>`, `>>`, `>!`, `^`, `*`, `AND`, `OR`, `MINUS` and refinements.
5. `$translate`, with ConceptMaps and simple SNOMED CT maps.
6. An admin page with uploads and a login, a guide, and a script that measures speed, memory and disk.

Later: the HL7 terminology tests, full ECL, codes made of several codes, `$closure`, syndication, R5 and XML.

Not planned: authoring, description logic, a general FHIR server, and hosting anyone's code systems.
