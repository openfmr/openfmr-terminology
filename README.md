# OpenFMR Terminology

A terminology server for FHIR R4, in one Go program with PostgreSQL. It is meant to hold complete code systems, such as SNOMED CT, LOINC and ICD, and to answer questions about them.

**It is new, and nobody has used it in earnest yet.** It loads code systems, also straight from a publisher's list of releases, says whether codes are right and what they mean, and searches in value sets. It understands nearly all of ECL, the query language of SNOMED CT, and codes of SNOMED CT that are made of several codes. It translates codes with maps between code systems, and tells other programs which of their codes is under which. Questions and answers can be JSON or XML. It has an admin page in the browser. See [what is next](docs/plan.md).

It never says that a code is wrong unless it has all codes of that version and fully understood the question. Otherwise it says that nobody knows, and why.

It contains no code system. You get the files from their publishers, and **you must check that their terms allow your use**.

## Try it with made-up codes

You need Go and PostgreSQL 16 or newer. This makes two releases with 50,000 made-up concepts, and loads them:

```sh
export OPENFMR_TERMINOLOGY_DATABASE_URL='postgres://postgres:...@127.0.0.1:5432/terminology'
go build -o bin/ ./cmd/...
bin/sample data/sample
bin/openfmr-terminology migrate
bin/openfmr-terminology load snomed -complete -rights-confirmed-by "Your name" data/sample/snomed-20260101
bin/openfmr-terminology load snomed -complete -rights-confirmed-by "Your name" data/sample/snomed-20260701
bin/openfmr-terminology list
bin/openfmr-terminology show http://snomed.info/sct 49999999102
```

Then start the server, and ask it in another terminal:

```sh
bin/openfmr-terminology serve &
sleep 2
curl 'http://127.0.0.1:8170/fhir/CodeSystem/$validate-code?url=http://snomed.info/sct&code=49999999102'
curl 'http://127.0.0.1:8170/fhir/ValueSet/$expand?url=http://snomed.info/sct?fhir_vs=isa/49999999102&count=5'
curl 'http://127.0.0.1:8170/fhir/ValueSet/$expand?url=http://snomed.info/sct?fhir_vs&filter=num+hall+30&displayLanguage=es&count=5'
curl 'http://127.0.0.1:8170/fhir/ConceptMap/$translate?url=http://snomed.info/sct?fhir_cm=900000000000527005&system=http://snomed.info/sct&code=509999999101'
```

Or do all this in the browser, at `http://127.0.0.1:8180`. The test login lets everyone on your computer in, and nobody else:

```sh skip
bin/openfmr-terminology admin -test-login
```

**[The guide](docs/guide.md)** says how to connect the OpenFMR engine, what is answered, and what is not. [Speed, memory and disk](docs/measure.md) has measurements that you can repeat.

While a load runs, `loads` in another terminal shows how far it is, and `stop` with its number stops it.

## Load a release

| Format | What to give | Also needed |
|---|---|---|
| `snomed` | The zip or folder of a complete edition in the format RF2 | |
| `loinc` | The zip or folder of a release, or only `Loinc.csv` | `-version` |
| `icd11` | The zip or file `SimpleTabulation-ICD-11-MMS-en` | |
| `icd10` | One XML file in the format ClaML | `-url` |
| `csv` | One table | `-url`, `-version`, `-code` |
| `fhir` | A FHIR package (`.tgz`), or a folder or zip with JSON or XML files | |

`openfmr-terminology load FORMAT -h` lists all options.

- **`-rights-confirmed-by` is always needed.** With your name you confirm that you may use the files. The name and time are saved.
- **All or nothing.** A load can be used only when all of it is there. If it fails, is stopped or crashes, nothing changes, and the versions that were there still work.
- **Versions stay side by side** until you `remove` the load that brought them.
- **SNOMED CT needs the complete edition** to say that a code is wrong. A release with fewer than 300,000 concepts counts as a part: codes that are not in it are "not known", and it can't be searched. The made-up releases above are small, so they need `-complete`. Never use that with a part of SNOMED CT.
- A national extension needs [the release that it builds on](docs/guide.md#snomed-ct-extensions), and is refused without it.
- **A table is not taken to be complete** unless you say so with `-complete`.
- Codes in a circle, each above the other, count as equivalent. The load lists them.

What was tested with real files: ICD-11 with WHO's complete English file for 2026-01, and FHIR packages with HL7 Terminology 7.6.0, where every code and 2,434 value sets were compared with a separate calculation. SNOMED CT was tested with the small set of 2,287 concepts for the [HL7 tests](docs/hl7-tests.md), but not with a complete edition. LOINC, ICD-10 and tables were tested **only with made-up files** in the layout that we know from their publishers, so please report a real release that is refused.

## Work on it

`scripts/test.sh` runs all tests on PostgreSQL 16 and 18, with Docker. `scripts/test-engine.sh` runs the real OpenFMR engine against this server. Read [AGENTS.md](AGENTS.md) first.

Licence: [Apache 2.0](LICENSE)
