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
- The server can only read the database, unless you start it with `-closure` (see [Closure tables](#closure-tables)). Load and remove with the commands or the [admin page](#admin-page), also while it runs.

## Admin page

A page in the browser to load releases, see how far a load is, choose the version that answers, search, and remove. It is a separate program, because the FHIR server can't change what is loaded.

To try it, only on your own computer:

```sh skip
openfmr-terminology admin -test-login
```

For real use, people log in at **your login server**. Any server that follows OpenID Connect works, such as Keycloak, Entra ID, Okta or Auth0. Register the page there as a web application, with the address `https://terminology-admin.example.org/login/done` for the way back. Then:

```sh skip
export OPENFMR_TERMINOLOGY_ADMIN_URL='https://terminology-admin.example.org'
export OPENFMR_TERMINOLOGY_ADMIN_ISSUER='https://login.example.org'
export OPENFMR_TERMINOLOGY_ADMIN_CLIENT_ID='terminology-admin'
export OPENFMR_TERMINOLOGY_ADMIN_CLIENT_SECRET='...'
export OPENFMR_TERMINOLOGY_ADMIN_USERS='chief@example.org,someone@example.org'
openfmr-terminology admin
```

- **Only the people in `…_USERS` may enter**, and they may do everything. Name them by their email address, which the login server must have verified, or by their `sub`.
- It listens on `127.0.0.1:8180`; `-listen` changes that. It speaks HTTP, so put a proxy with HTTPS in front of it. The proxy must pass on the `Host` name, and allow large and slow uploads: a complete SNOMED CT edition has about 1 GB, and the limit is 8 GB.
- A file waits in the folder for temporary files until it is loaded. If that is too small, choose another one with `-upload-dir`. If the program crashes, folders named `openfmr-terminology-…` can stay there. Delete them.
- One file is loaded at a time. If you stop the program, a load that it runs is undone.
- Who confirmed the rights for a file is saved with the load. The log says who loaded, chose, stopped and removed something.
- After 8 hours, or when the program restarts, everyone logs in again. Someone whom you take off the list stays in until the program restarts, and it must restart to read the list.
- **To load from a publisher's list on the page**, start it with `-feed ADDRESS`, and set the user and password as for the [command](#releases-from-a-publishers-list). Only this one list can be used, and nobody can enter another address in the browser.
- Loading a table with a second file for its hierarchy, or only some lines of it, works only with the command.

## Releases from a publisher's list

SNOMED International and several national centres have a list of their releases, in the Atom Syndication Format. Anyone may read the list; the files need an account there, and often a licence.

```sh
openfmr-terminology feed https://mlds.ihtsdotools.org/api/feed
```

shows the newest release of each item, and which are loaded. `-all` shows everything, and why something can't be loaded. Then load a release by its version, or the newest one by its item, which is the version without the date:

```sh
export OPENFMR_TERMINOLOGY_FEED_USER=... OPENFMR_TERMINOLOGY_FEED_PASSWORD=...
openfmr-terminology feed -load http://snomed.info/sct/900000000000207008 -rights-confirmed-by "Your name" https://mlds.ihtsdotools.org/api/feed
```

- **If it is loaded already, nothing is downloaded.** So a timer can run this every day. The new version answers as described in [which version answers](#which-version-answers). Whoever is named confirms the right to use every release that is loaded this way.
- If the publisher gives tokens instead, set `OPENFMR_TERMINOLOGY_FEED_TOKEN_URL` too. The user and password are then the client and its secret.
- The user, password and token only go to the address of the list and to the token address, and only with HTTPS. If a file is somewhere else, it is asked for without them.
- **The file must match the checksum in the list**, or it is not loaded. If the list has none, the command says so.
- **SNOMED CT extensions:** `builds on` names the release that an extension needs. It is downloaded from the same list and [loaded together with it](#snomed-ct-extensions). If the list doesn't have it, get it from its publisher and add `-with FILE.zip`.
- What can be loaded: SNOMED CT with Snapshot files, and packages, Bundles and resources that the list says are for FHIR R4.
- The download needs space in the temporary folder (`TMPDIR`), up to 8 GB, and is removed afterwards.

## SNOMED CT extensions

A national extension only has what its publisher added or changed. Load it together with the release that it builds on, usually the international edition. The result is one complete edition, with the version of the extension:

```sh
openfmr-terminology load snomed -with INTERNATIONAL.zip -rights-confirmed-by "Your name" EXTENSION.zip
```

To try it with made-up codes, after the steps in the [README](../README.md#try-it-with-made-up-codes):

```sh
bin/openfmr-terminology load snomed -complete -with data/sample/snomed-20260101 -rights-confirmed-by "Your name" data/sample/snomed-extension-20260301
```

- **It must be exactly the version that the extension was made for.** The files say which one that is, and any other is refused. If a further release is missing, the error names it. `-with` can be repeated.
- If both have the same row, the newer one counts.
- If a publisher offers a complete edition, with the international content in it, load that alone.
- On the admin page, the form for SNOMED CT has a field for what an extension builds on. Both files together may have 8 GB.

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
| `CodeSystem/$lookup` | `system`, `version`, `code`, `coding`, `displayLanguage`, `property` |
| `CodeSystem/$subsumes` | `system`, `version`, `codeA`, `codeB`, `codingA`, `codingB` |
| `ValueSet/$validate-code` | `url`, `valueSetVersion`, `system`, `systemVersion`, `code`, `display`, `coding`, `codeableConcept`, `abstract` |
| `ValueSet/$expand` | `url`, `valueSetVersion`, `filter`, `count`, `offset`, `activeOnly`, `displayLanguage`, `includeDesignations`, `excludeNested` (lists are always flat) |
| `ConceptMap/$translate` | `url`, `conceptMapVersion`, `system`, `version`, `code`, `coding`, `codeableConcept`, `source`, `target`, `targetsystem`, `reverse` |
| `$closure`, only with `POST` | `name`, `concept`, `version`, `reset`, `dispose` |
| All but `$closure` | `tx-resource`, `system-version`, `force-system-version`, `check-system-version` |
| Both `$validate-code` | `lenient-display-validation`, `displayLanguage` |
| `$lookup`, `$expand` and both `$validate-code` | `useSupplement` |
| `CodeSystem`, `ValueSet`, `ConceptMap` | `url`, `version`, `_id`, `_elements`, `_count`, `_offset` |

With `GET`, or `POST` and a `Parameters` resource. **Any other parameter is refused**, because ignoring it could make the answer wrong.

**JSON and XML** both work, for questions and answers. `_format` or `Accept` chooses, such as `application/fhir+xml`. Without them, the answer has the format of the question, and JSON after a `GET`. XML with anything that FHIR R4 does not have is refused. If a loaded resource has such a part, it can be read only as JSON.

## Definitions in the question

A question can bring its own code systems, value sets and maps, each in a parameter `tx-resource`. `$expand` and `ValueSet/$validate-code` also take the value set itself, in `valueSet`. Send them with `POST`.

- **They are only for this question.** Nothing is saved.
- They replace a loaded one with the same address and version. What they use can be loaded or sent.
- A whole request can have 1 MB. A code system that is too deep for an answer in time is refused with `too-costly`.
- [Supplements](#supplements) can be sent too.

## "Wrong" and "not known"

`"result": false` means that the code is certainly wrong. If the server can't be certain, it answers with an error and the reason:

| Status | When |
|---|---|
| `404` | The code system, the value set or the version that was named is not loaded |
| `422` | Not all codes of that code system are loaded. SNOMED CT with fewer than 300,000 concepts counts as a part |
| | The code is made of several codes, and the files don't show the answer, see [below](#codes-made-of-several-codes). Those of ICD-11 are not supported |
| | The code is not in the version that answers, but in another one that is loaded |
| | ICD-10: the file says that a category can have more characters, but not which |
| | LOINC: groups (`LG…`), and parts or answers if their files were missing |
| | The value set uses something that is not supported, or that is not loaded |
| | It would take more than 3.5 seconds |

- A code that is no longer active is right, with `inactive`. But it is under no other code, so it is not in value sets such as "everything under this code".
- **Why**: a "no" has `issues`, an OperationOutcome that says what is wrong and where. Its codes are from HL7's list `tx-issue-type`: `invalid-code` (there is no such code), `not-in-vs` (it is not in the value set), `invalid-display` and `code-rule` (it only groups others). A refusal has such a code too, if one fits. No text repeats the code, because it can say something about a patient and texts often end in logs.
- A wrong `display` does not make a code wrong. The answer then has a `message`. This is also said if the name is in another language than `displayLanguage`. With `lenient-display-validation=false`, it makes the result `false`.
- Of a `codeableConcept`, one right code is enough.
- A code that only groups others is right, unless you send `abstract=false`.

## Which version answers

If the question names none:

1. the one that you chose: `openfmr-terminology default URL VERSION`
2. if you chose none, the newest

A question can also choose, with an address, `|` and a version in each of these:

| | |
|---|---|
| `system-version` | The version to use where none is named |
| `force-system-version` | The version to use in any case |
| `check-system-version` | No answer may come from another version |

A version can be a pattern, such as `1.x`. The newest one that fits answers.

**SNOMED CT with several editions has no answer until you choose one**, because each has its own national codes. Choose an edition without a date, and its newest version always answers:

```sh skip
openfmr-terminology default http://snomed.info/sct http://snomed.info/sct/900000000000207008
```

## Value sets

They come from the FHIR packages that you load. These also work without loading anything but the code system:

- `http://snomed.info/sct?fhir_vs`, `…?fhir_vs=isa/CODE`, `…?fhir_vs=refset` and `…?fhir_vs=refset/CODE`, also with an edition or version in front of the `?`
- `http://snomed.info/sct?fhir_vs=ecl/EXPRESSION`, see [ECL](#ecl)
- `http://loinc.org/vs`, `http://loinc.org/vs/LL…` for an answer list, and `http://loinc.org/vs/LP…` for everything under a part

Supported filters: `is-a`, `descendent-of`, `is-not-a` and `generalizes`; `parent`, `child` and `ancestor`; `=`, `in`, `not-in` and `exists` on the properties of a code system; reference sets of SNOMED CT with `in`, and ECL with `constraint` and `=`. Not yet: `regex`, and LOINC parts named by their code.

- In FHIR code systems, `status`, `inactive` and `deprecated` mean what FHIR says. Each code is inactive or not, and deprecated or not, also if nothing says so.
- Codes that are taken out of one version of a code system are out in every version, unless the value set also includes that version.
- **A definition with an extension that changes its meaning** (`modifierExtension`) is never used. Loading leaves such a code system out, and says so.

`$expand` gives at most 1000 codes at a time. Without `count`, a larger value set is refused with `too-costly`.

## ECL

ECL (Expression Constraint Language) describes sets of SNOMED CT concepts. Encode it in the address twice: once for the address of the value set, and once as a parameter. `curl` does the second one here:

```sh skip
curl -G http://127.0.0.1:8170/fhir/ValueSet/\$expand --data-urlencode 'url=http://snomed.info/sct?fhir_vs=ecl/%3C%20138875005' -d count=20
```

| Supported | |
|---|---|
| `<` `<<` `<!` `<<!` | Under a concept: all steps, or one step with `!`. Twice the sign includes the concept itself |
| `>` `>>` `>!` `>>!` | Above it |
| `^` | Members of a reference set |
| `*` | Every concept |
| `AND` or `,`, `OR`, `MINUS` | Different ones need brackets |
| `X: A = B, C != D` | Concepts in X with these relationships. `!=` asks for a value that is not in D |
| `X: { A = B, C = D }` | Both in the same relationship group |
| `X: [0..1] A = B`, `X: [1..*] { … }` | How many such relationships, or groups, a concept has |
| `X: R A = B` | The other way round: concepts to which something in B leads |
| `X . A` | What the concepts in X have as A |
| `X: A >= #2.5`, `A = "text"`, `A = wild:"te*"`, `A = true` | Numbers, texts, and true or false. `#2.5` and `#2.50` are the same |
| `!!> X`, `!!< X` | Concepts in X with no other one of X above them, or below them |
| `X {{ C active = true, … }}` | Concepts with this status: `active`, `definitionStatus`, `definitionStatusId`, `moduleId`, `effectiveTime` |
| `X {{ term = "hea att", … }}` | Concepts with a name that fits all of it: `term`, `language`, `type`, `typeId`, `dialectId`. Each word is the start of a word of the name. With `wild:`, `*` stands for anything |
| `X {{ + HISTORY }}` | Also the old concepts of which something in X took the place. `HISTORY-MIN`, `-MOD` and `-MAX`, or your own reference sets: `HISTORY (…)` |
| `descendantOf X`, `memberOf X`, … | The long form, with words |
| `\|name\|` and `/* comment */` | Read but not checked |

- **Refused by name, with `422`:** filters on the members of a reference set (`{{ M … }}`), on names that are no longer active, and on the date, module or number of a name; `dialect` with a short name such as `en-us`; `^R`, `^ [fields]`, `R` inside a group, and `|Is a|` as an attribute.
- Codes of other systems, such as `LOINC#…`, are refused as not valid.
- `effectiveTime` and history need a release that was loaded with a version of this server that keeps them. For older loads, the answer says to load it again.
- A concept or reference set that is not in the loaded version is also refused. The answer would be a guess.
- `*` includes concepts that are no longer active. Add `activeOnly=true` to leave them out.
- `*` as an attribute means every attribute, but not `|Is a|`.
- A relationship outside of a group (group 0) counts as a group of its own, as SNOMED International's editorial guide says, but only if the group asks for it. So `X: { [0..0] A = B }` needs a real group without such an A.
- A filter on names may look at 100,000 names one by one. Above that, the answer is `422`.

## Codes made of several codes

SNOMED CT can describe what has no code of its own, such as a disease with the exact place where it is (postcoordination):

```
DISEASE:{PLACE=LIVER}
```

`$validate-code`, `$lookup`, `$subsumes` and value sets understand such codes. The release itself says what may go together, in its *machine readable concept model* (MRCM).

- **No** means that it does not follow the grammar, has a code that does not exist, or breaks a mandatory rule of the release. Rules that the release calls optional are not checked.
- **What it is called** is made from the names of its parts, as in `CODE|name|:{CODE|name|=CODE|name|}`. The names in the code itself are not checked.
- **What is under what** is worked out from the relationships and definitions in the files. That one is under the other can be shown this way, but not that it isn't. So `$subsumes` never answers `not-subsumed` for such codes, but `422`.
- **In value sets**, `is-a`, `descendent-of`, lists, reference sets, `expressions` and ECL work, if the answer is certain. For `<!`, `>`, filters in `{{ }}`, and `[0..1]` in ECL it is `422`.
- With a code that is no longer active in it, the answer is `422`.
- `$expand` can't list them. A value set that names one is refused.
- **A release that was loaded before this was supported must be loaded again**, because its rules were not kept. Until then, the answer is `422`.

## Search

`filter` in `$expand` finds codes by their names, for lists that shorten while someone types:

```sh skip
curl 'http://127.0.0.1:8170/fhir/ValueSet/$expand?url=http://snomed.info/sct?fhir_vs&filter=fev+mil&count=20'
```

- Each word is the start of a word in the name, in any order. All of them must be in the same name.
- It searches the names in **all loaded languages**. Capital letters and accents don't matter.
- A whole code also finds itself.
- The shortest matching name comes first, and codes that are no longer active come later.
- Definitions are not searched.
- **Languages without spaces between words**, such as Chinese, Japanese and Thai, are not split into words yet. Only the start of a name, or of a part after a space or punctuation, is found.
- A list with `count` has no `total` if counting takes too long.
- Versions that were loaded before the server could search are refused with `422`. Remove and load them again.

## Languages

`displayLanguage` chooses the language of `display` in `$lookup`, `$expand` and `$validate-code`, such as `es` or `es-MX, es, en`. Codes without a name in it keep their usual display. For SNOMED CT it can also be a language reference set, such as `en-x-sctlang-90000000-00005080-04`.

## Supplements

A supplement is a FHIR `CodeSystem` that only adds names and properties to the codes of another one, such as a translation. Load it like any FHIR file, or send it in `tx-resource`.

- **It is used if** it is marked as global (`codesystem-supplement-global`), a question names it in `useSupplement`, or the value set needs it (`valueset-supplement`). One that is for another version of the code system is not used.
- Its names count as right names, can be searched, and are shown with `displayLanguage`. In the same language, the code system's own name comes first.
- Value sets can filter on its properties.
- **It never decides** which codes exist, which are active, or what is under what. A code that only a supplement has is "not known".
- If a supplement that is asked for is not there, there is no answer.
- `$lookup` and `$expand` say in `used-supplement` which ones they used.

Supplements in packages that were loaded before this was possible were left out. Load these packages again.

Some code systems leave codes for their users to define (`codesystem-reservedCodeSpace`). Such a code is "not known" too, unless the code system lists it. Packages that were loaded before must be loaded again for this.

## Maps

`ConceptMap/$translate` finds the matching codes in another code system:

```sh skip
curl 'http://127.0.0.1:8170/fhir/ConceptMap/$translate?url=http://snomed.info/sct?fhir_cm=900000000000527005&system=http://snomed.info/sct&code=CODE'
```

Maps come from two places, and `openfmr-terminology maps` lists them:

- **ConceptMaps** in the FHIR packages that you load.
- **SNOMED CT releases**, at the address `http://snomed.info/sct?fhir_cm=REFSET`:

| Reference set | What it gives |
|---|---|
| `900000000000527005` SAME AS | What to use for an old concept: `equal` |
| `900000000000526001` REPLACED BY | `equivalent` |
| `900000000000523009` POSSIBLY EQUIVALENT TO, `900000000000530003` ALTERNATIVE | `inexact` |
| Simple maps to or from other code systems | `relatedto`, because the files don't say how close |

The files of simple maps don't say which code system they are for. Name it when you load, or the answers have a code without a system:

```sh skip
openfmr-terminology load snomed -rights-confirmed-by "Your name" -map-system REFSET=http://example.org/codes RELEASE.zip
```

- **Look at how close each match is** before you use it. `wider`, `narrower` and `inexact` are not the same thing. What the map comments is in `message`.
- `"result": false` means that the map was understood and has no match for this code. It does not mean that no such code exists.
- Without `url`, all loaded maps that fit are used, and each match names its map in `source`. **Name the map if you can**: maps are made for a purpose.
- `reverse=true` finds which codes are mapped to this one. `wider` then becomes `narrower`.
- **Refused by name, with `422`:** maps with rules, such as from SNOMED CT to ICD-10, which can depend on the age or sex of the patient; matches that depend on other facts; maps that use another map; and maps in the way of FHIR R5.
- Maps that were loaded before the server could translate must be loaded again.

## Closure tables

A program that searches its own records for "this code and everything under it" can keep a table of which of its codes is under which. `$closure` tells it the lines for that table, so it needs no hierarchy of its own. This is off unless you start the server with

```sh
openfmr-terminology serve -closure
```

because the server then **keeps the codes that are sent to it**, in its database. They are codes from records, without anything about who they belong to.

1. Start a table with only its name: `POST /fhir/$closure` with `{"resourceType":"Parameters","parameter":[{"name":"name","valueString":"problems"}]}`. This also empties a table that is there.
2. Send each code that is new to you, as `concept` with a `valueCoding`. Up to 1,000 at once.
3. The answer is a `ConceptMap`. Add its lines to your table: `"code": "A"` with the target `"B"` and `subsumes` means that A is under B. That a code is under itself is not said.

- **Keep the `version` of the last answer that you saved.** If an answer gets lost, sending the codes again brings nothing new. Ask with `name` and your `version` instead, and you get all lines since then.
- **No line means "not under it"**. So codes are only taken if that is certain: the code system must be loaded completely, and codes of SNOMED CT that are made of several codes are refused. If one code is refused, none of that request is added.
- **When another version of a code system answers**, every request gets `422` with `conflict`. Start the table again and send all codes. If you name the `version` in each Coding, this only happens when that version is removed.
- **Each program needs a name of its own.** Everyone who may ask can also add to a table, start it again, and remove it.
- `dispose` with `true` removes a table. The administrator sees all with `openfmr-terminology closures`, and removes one with `openfmr-terminology forget NAME`.
- There can be 1,000 tables, with 200,000 codes each, and 200,000 lines in one answer.

## What `$lookup` tells

The name, the names in other languages, the codes one step above, and all properties. SNOMED CT relationships are properties too, and those that belong together are in one property `609096000`. The codes one step below come only with `property=child`.

For ICD-11, answers always have the URI together with the code and the title, as WHO wants.
