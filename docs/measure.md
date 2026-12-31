# Speed, memory and disk

`cmd/measure` makes up a code system about as large as SNOMED CT, loads it, and asks questions. It needs an empty database of its own:

```sh skip
export OPENFMR_TERMINOLOGY_DATABASE_URL='postgres://postgres:...@127.0.0.1:5432/measure'
go run ./cmd/measure
```

One result, on a laptop that did nothing else:

```text
darwin/amd64, 8 processors, PostgreSQL 18.7, 500000 made-up concepts

Loading          41.6 s
Memory to load   503 MB, without PostgreSQL
Disk             1514 MB

Milliseconds, one question at a time         median      95%  slowest    asked
Is this code right?                             2.3      4.0     12.6      200
What does it mean?                             16.4     28.0     44.4      200
Is it under another one?                        2.4      4.1     12.0      200
Is it in this value set?                        3.0      5.8      9.3      200
List 20 codes under one                         3.0      6.9    533.7      200
Search for a number in a name                  40.0     59.6    102.3      130
Search for a very common word                 994.9   1064.1   1064.1       20
Translate                                       2.1      3.5      7.1      200

Memory to answer 17 MB, without PostgreSQL
```

- **Measure on your own computer.** Another one can be much faster or slower.
- PostgreSQL ran on the same computer and did not wait for the disk (`fsync=off`), so real loading is slower. Its own memory is not counted.
- One question is asked at a time. This does not say how many people can ask at once.
- The codes are made up. In real code systems, names and relationships are spread differently.
- The very common word is in the name of every made-up concept, which is the worst case.
