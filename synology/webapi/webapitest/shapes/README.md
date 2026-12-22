# Reply shapes recorded from a real DSM

Each file is one read call made to a DSM, and the shape of its answer: the
keys and JSON types, never the values. `CheckRecordings` compares the
stand-in DSM's fakes with them, so a fake cannot drift from what DSM answers.

Record them again from a test DSM (a Virtual DSM is fine) with:

```bash
SYNOLOGY_ACC_EXTERNAL=1 SYNOLOGY_RECORD_SHAPES=1 TF_ACC=1 \
  go test ./synology/provider/ -run TestRecordReplyShapes -v
```

The calls recorded are listed in `synology/provider/shapes_record_test.go`.
Read the files before committing them: a key named after an object (a user
or a shared folder) would show its name.
