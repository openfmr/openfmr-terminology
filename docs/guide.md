# Guide

## Start the server

```sh
openfmr-terminology migrate
openfmr-terminology serve
```

The FHIR address is then `http://127.0.0.1:8170/fhir`, and only this computer can reach it. For others, choose `-listen` and who may read:

| | |
|---|---|
| `OPENFMR_TERMINOLOGY_READ_TOKEN` | Everyone who asks must send this token, as `Authorization: Bearer …`. At least 20 characters |
| `-open` | Everyone who reaches the address may read. Only for a private network |

- The server speaks HTTP. For HTTPS, put a proxy in front of it.
- **The proxy must not log addresses.** Codes are in the address when a program asks with `GET`, and a code can say something about a patient. This server never logs them. Programs that can should ask with `POST`.
- `/healthz` says that the program runs, and `/readyz` that its database answers.
- The server can only read the database. Load and remove with the commands, also while it runs.

## Connect the OpenFMR engine

```sh
export OPENFMR_TERMINOLOGY_URL='https://terminology.example.org/fhir'
export OPENFMR_TERMINOLOGY_TOKEN='...'   # the same as OPENFMR_TERMINOLOGY_READ_TOKEN here
```

- The engine sends a token only over HTTPS or to the same computer. Between two containers on a private network without HTTPS, use `-open`.
- The engine remembers "right" for a day and "not known" for an hour. **Restart it after you load something**, to use it at once.
- If this server is down, the engine refuses no record because of that.

## What it answers

| Request | Parameters |
|---|---|
| `CodeSystem/$validate-code` | `url`, `version`, `code`, `display`, `coding`, `codeableConcept`, `abstract` |
| `CodeSystem/$subsumes` | `system`, `version`, `codeA`, `codeB`, `codingA`, `codingB` |
| `ValueSet/$validate-code` | `url`, `valueSetVersion`, `system`, `systemVersion`, `code`, `display`, `coding`, `codeableConcept`, `abstract` |
| `ValueSet/$expand` | `url`, `valueSetVersion`, `count`, `offset`, `activeOnly` |
| `CodeSystem`, `ValueSet` | `url`, `version`, `_id`, `_elements`, `_count`, `_offset` |

With `GET`, or `POST` and a `Parameters` resource. Only JSON. **Any other parameter is refused**, because ignoring it could make the answer wrong.

## "Wrong" and "not known"

`"result": false` means that the code is certainly wrong. If the server can't be certain, it answers with an error and the reason:

| Status | When |
|---|---|
| `404` | The code system, the value set or the version that was named is not loaded |
| `422` | Not all codes of that code system are loaded |
| | The code is made of several codes, as SNOMED CT and ICD-11 allow |
| | The code is not in the version that answers, but in another one that is loaded |
| | ICD-10: the file says that a category can have more characters, but not which |
| | LOINC: groups (`LG…`), and parts or answers if their files were missing |
| | The value set uses something that is not supported, or that is not loaded |
| | It would take more than 3.5 seconds |

- A code that is no longer active is right, with `inactive`. But it is under no other code, so it is not in value sets such as "everything under this code".
- A wrong `display` does not make a code wrong. The answer then has a `message`.
- A code that only groups others is right, unless you send `abstract=false`.

## Which version answers

If the question names none:

1. the one that you chose: `openfmr-terminology default URL VERSION`
2. if you chose none, the newest

**SNOMED CT with several editions has no answer until you choose one**, because each has its own national codes. Choose an edition without a date, and its newest version always answers:

```sh skip
openfmr-terminology default http://snomed.info/sct http://snomed.info/sct/900000000000207008
```

## Value sets

They come from the FHIR packages that you load. These also work without loading anything but the code system:

- `http://snomed.info/sct?fhir_vs`, `…?fhir_vs=isa/CODE`, `…?fhir_vs=refset` and `…?fhir_vs=refset/CODE`, also with an edition or version in front of the `?`
- `http://loinc.org/vs`, `http://loinc.org/vs/LL…` for an answer list, and `http://loinc.org/vs/LP…` for everything under a part

Supported filters: `is-a`, `descendent-of`, `is-not-a` and `generalizes`; `parent`, `child` and `ancestor`; `=`, `in`, `not-in` and `exists` on the properties of a code system; and reference sets of SNOMED CT with `in`. Not yet: ECL, `regex`, LOINC parts named by their code, and value sets inside a request.

`$expand` gives at most 1000 codes at a time. Without `count`, a larger value set is refused with `too-costly`.
