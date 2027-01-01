# The HL7 terminology tests

HL7 has [tests for terminology servers](https://hl7.org/fhir/uv/tx-ecosystem/testcases.html). They send made-up code systems and value sets along with each question, and compare the whole answer with the one they expect.

**This server does not pass them yet: 320 of the 1,080 general tests pass** (tests 1.12.0, runner 7.0.11). Most of the others fail because this server refuses the question, or says the same in another form. So we also compared only what the answers say: yes or no, and which codes are listed.

| General tests | |
|---|---|
| Both say the same | 576 |
| This server says yes, HL7 says no | 51 |
| This server says no, HL7 says yes | 0 |
| This server refuses, HL7 has an answer | 281 |
| A search finds more here | 2 |
| Both refuse | 139 |
| Other answers, not compared, mostly of `$lookup` | 31 |

## Where the answers differ

This is on purpose, because a "no" here means that the code is certainly wrong:

- **A wrong `display`** (45 tests), also one in another language than asked for. It can be right in a translation that is not loaded. The answer is yes, with a `message` if no loaded name fits. The language can only be chosen with `displayLanguage`, not with a header or in the value set. Send `lenient-display-validation=false` for a no.
- **A `codeableConcept` with one right and one wrong code** (6 tests). FHIR R4 asks for one right code.
- **A search** (2 tests) looks at the names in all languages, and not only in one.

## Where only the form differs

- **Texts never repeat codes or addresses** here, because they often end in logs. At least 229 tests want them there, so they can't pass.
- Lists don't have the properties of each code, and have their own order.

## What is missing

- Some parameters, and filters such as `regex`.
- Value sets that have only a stored list of codes.
- Codes that users define in a part that a code system reserves for them. Here these are "not known".
- HL7 wants a "no" when a code system is not known. Here that is "not known".

## SNOMED CT

The tests have a small part of SNOMED CT, with 2,287 concepts, for testing only. All its concepts, names, relationships and reference sets were loaded as a separate calculation from the files finds them. With it loaded as complete, this server gave HL7's answer 258 times in the SNOMED CT tests: 149 lists, 85 times yes or no, and 24 times how two codes relate. It refused 79 questions that HL7 has an answer for. 12 answers of `$lookup` were not compared.

The answers differed 3 times:

- **The left side of the liver.** HL7 says no, because the liver is not in the list of what has a left and a right side. The release calls this rule optional, so the answer here is yes.
- **A wrong `display`** is a yes here, as above.
- One list had one concept more, because it was added to the files after the tests were published.

## Run them

The runner needs Java. It allows `http` only for servers in its settings:

```sh skip
echo '{"servers":[{"url":"http://localhost:8170/fhir","type":"fhir","authenticationType":"none","allowHttp":true,"allowPrivateNetwork":true}]}' > settings.json
java -jar validator_cli.jar txTests -tx http://localhost:8170/fhir -test-version 1.12.0 -mode general -fhir-settings settings.json -output results
```
