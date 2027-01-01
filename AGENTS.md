# Working on this repo

A terminology server for FHIR R4: one Go program and PostgreSQL. The [OpenFMR engine](https://github.com/openfmr/openfmr) and any other FHIR server ask it about codes.

## Rules

1. **Never a wrong "no".** Say that a code is wrong only if that version is complete and the question was fully understood. Otherwise say that it is not known.
2. **Never touch the engine's code or database.** It asks over HTTP, like everyone else.
3. **No country in the code.** National content comes from the files that are loaded.
4. **No real codes in this repo**, only made-up ones, except the few that a format itself needs. Publishers own their code systems.
5. **No codes, search texts, web addresses with them, or tokens in logs and error messages.** They can say something about a patient.
6. **A loaded version never changes.** A new release is a new version.
7. **Make no speed claim without a measurement that others can repeat.**
8. A new dependency needs a reason in the commit.
9. **Ask the maintainer** before you push, publish or deploy.

## Where things are

| Folder | What it does |
|---|---|
| `cmd/openfmr-terminology` | The commands |
| `cmd/measure` | Measures speed, memory and disk with made-up codes |
| `cmd/sample`, `internal/sample` | Makes up releases to test with |
| `internal/archive` | Opens zip, tgz and folders, with limits |
| `internal/feed` | Reads a publisher's list of releases, and downloads one |
| `internal/source` | Reads each publisher's format |
| `internal/words` | Splits names into words for searching |
| `internal/ecl` | Reads ECL expressions, and names what it does not support |
| `internal/expression` | Reads codes of SNOMED CT that are made of several codes |
| `internal/fhirxml` | Turns FHIR R4 from XML into JSON and back. `make` in it writes its table from HL7's definitions |
| `internal/graph` | Works out what is under what |
| `internal/load` | Saves a release, all or nothing. Finds loads that crashed |
| `internal/store` | Lists what is loaded, for the commands |
| `internal/answer` | Works out answers. The only place that may say "no" |
| `internal/server` | Turns FHIR requests into questions, and results into answers |
| `internal/admin` | The admin page: plain HTML without scripts, login, uploads |
| `internal/enginetest` | Tests with the real engine as the one that asks |
| `internal/database` | The tables. Never edit a migration that has been released |

Ports: 8170 for development, 8180 for the admin page, 8171 to 8175 for tests.

## Before you call a task done

- [ ] `scripts/test.sh` and `scripts/test-engine.sh` pass, with tests for the new behaviour.
- [ ] Anything that is calculated ahead is checked against a slow and simple calculation.
- [ ] README and guides say only what works, and you ran their commands.
