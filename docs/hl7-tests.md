# The HL7 terminology tests

HL7 has [tests for terminology servers](https://hl7.org/fhir/uv/tx-ecosystem/testcases.html). They send made-up code systems and value sets along with each question, and compare the whole answer with the one they expect.

**This server does not pass them yet: 151 of the 1,080 general tests pass** (tests 1.12.0, runner 7.0.11). Most of the others fail because this server refuses the question, or says the same in another form. So we also compared only what the answers say: yes or no, and which codes are listed.

| General tests | |
|---|---|
| Both say the same | 465 |
| This server says yes, HL7 says no | 31 |
| This server says no, HL7 says yes | 0 |
| This server refuses, HL7 has an answer | 430 |
| Both refuse | 139 |
| Other answers, not compared | 15 |

## Where this server says yes and HL7 says no

Both are on purpose, because a "no" here means that the code is certainly wrong:

- **A wrong `display`** (25 tests). It can be right in a translation that is not loaded. The answer is yes, with a `message` if no loaded name fits. Send `lenient-display-validation=false` for a no.
- **A `codeableConcept` with one right and one wrong code** (6 tests). FHIR R4 asks for one right code.

## What is missing

- Supplements of code systems. Most refusals are because of these.
- Value sets that have only a stored list of codes.
- HL7 wants a "no" when a code system is not known. Here that is "not known".
- The reasons in `issues`, with HL7's own codes, and `used-codesystem` in lists.

## SNOMED CT

The tests have a small part of SNOMED CT, with 2,287 concepts, for testing only. All its concepts, names, relationships and reference sets were loaded as a separate calculation from the files finds them. With it loaded as complete, all 82 questions that this server answered in the SNOMED CT tests got HL7's answer: 52 lists and 30 times yes or no. In one list there was one concept more, because it was added to the files after the tests were published. It refused 269 questions that HL7 has an answer for, most because of supplements, ECL that is not supported, and codes made of several codes.

## Run them

The runner needs Java. It allows `http` only for servers in its settings:

```sh skip
echo '{"servers":[{"url":"http://localhost:8170/fhir","type":"fhir","authenticationType":"none","allowHttp":true,"allowPrivateNetwork":true}]}' > settings.json
java -jar validator_cli.jar txTests -tx http://localhost:8170/fhir -test-version 1.12.0 -mode general -fhir-settings settings.json -output results
```
