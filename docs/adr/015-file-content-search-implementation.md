# Search in the content of files: implementation notes

Companion of [ADR 015](015-adr-file-content-search.md): the measures, the mapping, the query and the changes in the stack.

## How it was measured

- OpenSearch 2.17.1, one node, 2 GB of heap: the version of the [ADR 008 research](008-opensearch-architecture-research.md).
- 7,000 Wikipedia articles as plain text: 1,000 each in English, French, Spanish, German, Italian, Russian and Vietnamese, of 8 to 48 KB (15.9 KB on average, 111 MB in total).
- One index per mapping, one shard, no replica, merged to one segment. Sizes are read from the segment files.
- The stemmers were also run on lists of word forms, and the language detector on single sentences.

Limits of these measures:

- Wikipedia text is not office text: real files may be shorter and noisier.
- The cost of the words per document drops a little on a larger corpus, as the dictionary stops growing. The cost of the n-grams does not.
- Latencies are for 7,000 documents on a warm node, not for millions.
- Nothing was run in the stack: the extractors and the jobs are still to write.

## Index size

Size on disk per document with text, in KB:

| Mapping | Stored text | Terms | Postings | Positions | Offsets | Total | vs proposed |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Text stored, not indexed | 9.6 | | | | | 9.6 | -61% |
| One field, no stemmer | 9.6 | 1.3 | 1.2 | 4.9 | 2.7 | 19.7 | -21% |
| **Proposed: `content.<lang>` + `.exact`** | 9.6 | 2.7 | 2.2 | 7.7 | 2.9 | **25.0** | |
| + trigrams, no positions | 9.6 | 2.9 | 3.3 | 7.7 | 2.9 | 26.3 | +5% |
| + trigrams with positions | 9.6 | 2.9 | 4.1 | 18.1 | 2.9 | 37.6 | +50% |
| + 3-4 grams, as the names | 9.6 | 3.6 | 6.9 | 27.7 | 2.9 | 50.7 | +103% |

- The stored text is the `_source`, compressed: 0.61 times the raw text.
- The proposed mapping is 1.58 times the raw text. The `.exact` sub-field costs 27% over a single field.
- The ADR 008 research expected n-grams to multiply the index by 10 to 30. Measured: 1.5 to 2.

For one million files, with the model of the ADR 008 research (40% of the files have text, the others are 0.8 KB of metadata):

| Mapping | Primary size |
| --- | --- |
| Names only (today) | 0.8 GB |
| Proposed | 10.5 GB |
| + trigrams with positions | 15.5 GB |
| + 3-4 grams | 20.8 GB |

Indexing the 7,000 documents took 16 s with the proposed mapping, 25 s with trigrams and 36 s with 3-4 grams.

## Updates of the metadata

An OpenSearch `update` reads the document, merges the change and indexes the whole document again, the text included. Measured with 500 updates of the name in one bulk request:

| Documents | Time |
| --- | --- |
| Names only | 35 to 69 ms |
| With text (16 KB on average) | 0.9 to 1.2 s |
| With text, same values sent again | 27 ms (nothing is written) |

- That is about 2 ms per file with text. Indexing one text of 990,000 characters takes about 130 ms.
- Trashing or restoring a folder changes every file in it (`setTrashedForFilesInsideDir`): about 2 minutes of indexing for 50,000 files with text, in batches of 500.
- OpenSearch detects an update that changes no value, and does nothing.

## Matches inside words

Number of files returned for a part of a word, against the number of files that really contain it:

| Searched | Really contain it | Trigrams, no positions | Trigrams, phrase | 3-4 grams, phrase |
| --- | --- | --- | --- | --- |
| nformat | 1,243 | 2,704 | 1,243 (18 ms) | 1,243 (47 ms) |
| ocumen | 1,191 | 1,393 | 1,191 (4 ms) | 1,191 (9 ms) |
| ectricit | 71 | 762 | 71 (5 ms) | 71 (12 ms) |
| фотограф | 64 | 95 | 64 (2 ms) | 64 (3 ms) |
| thanh pho | 385 | 1,044 | 394 (4 ms) | 394 (7 ms) |

- Without positions, a long text has every trigram somewhere, so the wrong files match.
- With positions and a `match_phrase` query, the match is exact. The tokenizer drops spaces and punctuation, so "thanh pho" also finds "thanhpho".
- 3-4 grams find the same files as trigrams, for 35% more disk and 2 to 3 times the query time.

If matches inside words are wanted: a `ngram` sub-field with `min_gram` and `max_gram` at 3, default index options, queried with `match_phrase`. Like the names, it cannot match less than 3 characters.

## Stemming

Snowball stemmers, as named in the `stemmer` token filter of OpenSearch. The "light" stemmers of the built-in language analyzers mostly handle plurals and gender, so they are not used.

| Language | Stemmer | Extra filter | Forms that match | Forms that do not |
| --- | --- | --- | --- | --- |
| English | `porter2` | `possessive_english` | walk, walks, walked, walking; invoice, invoices, invoicing | went, gone, bought |
| French | `french` | elision (l', d', qu') | manger, mange, mangeait, mangeront, mangé, mangèrent; cheval, chevaux | mangeons, mangions; être, était |
| Spanish | `spanish` | | comer, como, comemos, comieron, comido; factura, facturas | voy, fue |
| Italian | `italian` | elision (l', dell', un') | mangiare, mangio, mangiamo, mangiato, mangeranno; fattura, fatture | sono, vado |
| German | `german` | | Rechnung, Rechnungen; Haus, Häuser, Hauses | machen, macht, gemacht; gehen, ging, gegangen |
| Russian | `russian` | | читать, читаю, читает, читали; документ, документы, документов | идти, шёл |
| Vietnamese | none | | no inflection | |

- Filters run in this order: lowercase, elision, stemmer, `asciifolding`. So "ecole" finds "école".
- An accent missing in an ending stops the stemmer: "mangerent" does not find "mangèrent".
- Stemming also merges unrelated words: "university" and "universe", "organization" and "organ". The exact forms rank first.
- German compound words are not split: "Nummer" does not find "Rechnungsnummer". Splitting them needs a dictionary on the OpenSearch nodes.
- Irregular verbs can be added later with an inline `stemmer_override` list in the index settings, with no file on the nodes.
- Without the elision filter, "l'école" is one token and "école" does not find it. The unstemmed analyzer needs it too.

Checked in OpenSearch with `_analyze`: "Ils mangeaient, nous mangeons, ils mangèrent l'école" gives `il mang nous mangeon il mang ecol`, and "Thành phố Hồ Chí Minh hóa đơn" gives `thanh pho ho chi minh hoa don`.

## Language detection

- Tried with [whatlanggo](https://github.com/abadojack/whatlanggo): small and pure Go. Its maintenance is to check before it is added.
- It was right and "reliable" on one sentence in French, English, Russian, German, Italian, Spanish and Vietnamese (with and without accents).
- It is not restricted to our languages: a Portuguese sentence is detected as Portuguese and goes to `content.und`. With a list of allowed languages, it would be forced into Spanish.
- Short text ("Invoice 2026-114") is reported as not reliable, and goes to `content.und`.
- A document in two languages is indexed under its main language. The words of the other one match as written only.

## Mapping

The document of a file gets `lang`, `content_md5` and `content`:

```json
{
  "name": "Facture novembre.pdf",
  "lang": "fr",
  "content_md5": "v1:rL0Y20zC+Fzt72VPzMSk2A==",
  "content": { "fr": "Veuillez trouver ci-joint la facture..." }
}
```

Added to the mapping of the files index, in `files_v2`, one `content.<lang>` per stemmed language:

```json
{
  "lang": { "type": "keyword" },
  "content_md5": { "type": "keyword", "index": false, "doc_values": false },
  "content": {
    "properties": {
      "fr": {
        "type": "text",
        "analyzer": "content_fr",
        "index_options": "offsets",
        "fields": { "exact": { "type": "text", "analyzer": "content_exact" } }
      },
      "und": { "type": "text", "analyzer": "content_exact", "index_options": "offsets" }
    }
  }
}
```

```json
{
  "filter": {
    "stem_fr": { "type": "stemmer", "language": "french" },
    "elision_fr": { "type": "elision", "articles_case": true, "articles": ["l", "m", "t", "qu", "n", "s", "j", "d", "c", "jusqu", "quoiqu", "lorsqu", "puisqu"] }
  },
  "analyzer": {
    "content_fr": {
      "type": "custom",
      "char_filter": ["filename_fold"],
      "tokenizer": "standard",
      "filter": ["greek_lowercase", "elision_fr", "stem_fr", "asciifolding"]
    },
    "content_exact": {
      "type": "custom",
      "char_filter": ["filename_fold"],
      "tokenizer": "standard",
      "filter": ["greek_lowercase", "elision_all", "asciifolding"]
    }
  }
}
```

- `filename_fold` and `greek_lowercase` are the filters of the names. The measures used `lowercase` in their place.
- `elision_all` is an elision filter with the French and the Italian articles.
- `offsets` lets the highlighter find the matches of `content.<lang>` without analyzing the text again.
- `.exact` has no offsets, so its text is analyzed again for a snippet. Over `index.highlight.max_analyzed_offset` (1,000,000), that fails the whole search. The limit counts UTF-16 units: a text of 600,019 emoji fails (checked). So the text is cut at 999,999 bytes of UTF-8, on a character boundary: a text never has more UTF-16 units than bytes.
- The request also sets `max_analyzer_offset` as a guard. Checked: with it, the same search succeeds, and the hit has no snippet.
- The analyzers, the mapping and the query fields are generated from one table of language, stemmer and elision list.
- Checked: a field can be added to an open index, an analyzer cannot. So the content comes with `files_v2`, as the ADR says. `number_of_shards` comes from the configuration, and the checkpoint ids (`search-index`, `search-index-sharings`) get the name of the index.

## Query

Added to the `should` clauses of the name, in `buildQuery`:

```json
[
  { "multi_match": { "query": "q", "operator": "and",
      "fields": ["content.en", "content.fr", "content.es", "content.de", "content.it", "content.ru", "content.und"] } },
  { "multi_match": { "query": "q", "operator": "and", "type": "bool_prefix",
      "fields": ["content.en.exact", "content.fr.exact", "content.es.exact", "content.de.exact", "content.it.exact", "content.ru.exact", "content.und"] } },
  { "multi_match": { "query": "q", "type": "phrase", "boost": 2,
      "fields": ["content.en", "content.fr", "content.es", "content.de", "content.it", "content.ru", "content.und"] } }
]
```

And on the request:

```json
{
  "_source": { "excludes": ["content"] },
  "highlight": {
    "pre_tags": ["\ue000"], "post_tags": ["\ue001"],
    "number_of_fragments": 1, "fragment_size": 150, "max_analyzer_offset": 999999,
    "fields": { "content.*": {} }
  }
}
```

- This query ran on the test index in 12 to 46 ms, and 106 ms for the first one. Searching "документов" highlights "документы" too; "informat" finds "Informationstheorie" through the prefix clause.
- The prefix clause on the content is left out when the last word has fewer than 3 characters. In `bool_prefix`, that word expands to every term of the `.exact` fields that starts with it, in the whole shard, and one letter matched 6,671 of the 7,000 test files. On 7,000 files, a prefix of one or two letters took 4 to 34 ms; on millions, it is to measure in the load test.
- `_source.excludes` on the request keeps the text out of the response. The text stays in the stored `_source`: the highlighter reads it.
- The tags are two private-use characters, U+E000 and U+E001. The stack removes them from the snippet and returns their positions, so no HTML leaves the stack.
- Icon fonts use these characters in PDF and HTML files (Material Icons start at U+E000). Both are removed from the text at extraction, so a snippet only has the ones of the highlighter.
- A hit can have a snippet for `content.<lang>`, for `content.<lang>.exact` and for `content.und`: the stack keeps the first it finds in that order. Both fields of a language stay in the request: while the user types, the last word only matches `.exact`, and OpenSearch cannot highlight a field only when another gave nothing.
- On the texts of the test (16 KB), the highlight is in the times above. On large texts it is slow. For a page of 100 hits of about 1 MB each: 283 ms with no highlight, 3.4 s with `content.<lang>` alone, 8.3 s with both fields, and 1 to 1.8 s for a page of 20. The offsets do not help there, and a lower `max_analyzer_offset` only shortens the work on `.exact`. The cap on the text is what bounds this time: see the open questions of the ADR.
- With elision, the mark covers the article: "[L'informatique]".
- The scores of the clauses add up, so the boost of the name clauses puts a name match first most of the time, not always. The weights are not tuned. `rankingVersion` must be raised.

## Extraction

- PDF: `gs -q -dNOPAUSE -dBATCH -dSAFER -sDEVICE=txtwrite -sstdout=%stderr -sOutputFile=- -`, as a new method next to `ExtractPage` in `pkg/pdf`, with a timeout, a memory limit and a cap on the output. Its `stderr` is cut before it is logged. `-sstdout=%stderr` keeps the warnings out of the text. Not run yet: Ghostscript was not on the test machine. Ghostscript already reads every uploaded PDF today: the thumbnail trigger pushes a job for each `pdf` file, and ImageMagick renders it with Ghostscript.
- Office files: a zip reader, limited per entry and in total against zip bombs. The text nodes of these entries are kept, with a line break at the end of paragraphs and cells:

| Type | Entries |
| --- | --- |
| docx | `word/document`, `word/footnotes`, `word/header`, `word/footer` |
| xlsx | `xl/sharedStrings` (cell text; numbers and sheet names are left out) |
| pptx | `ppt/slides/slide`, `ppt/notesSlides/` |
| odt, ods, odp | `content.xml` |

- A prototype of the zip reader was run on real docx files (one with merged table cells) and on small hand-made xlsx, pptx and odt files.
- The zip reader reads the VFS file directly (`zip.NewReader`), on every backend. On Swift, the first `ReadAt` loads the whole object in memory (`swiftFileOpenV3.ReadAt`), as the unzip worker relies on. So the size of the file (`ByteSize`) is checked against the cap before it is opened.
- The text of a note comes from `note.Document.Text`, not from its Markdown: the `**`, `#`, pipes and link URLs would be in the index and in the snippets. A `.docs-note` file is read as is.
- Opening the content of a file (a note from its metadata, the others from the VFS) is shared with `resolveContent` of `model/rag`.
- The text is composed (NFC) before it is indexed, as the names are.

## Changes in the jobs

- `bulkActions` (`model/search/index.go`) sends `index` actions, which replace the whole document. It sends `update` actions with `doc_as_upsert` instead. A field that can disappear, like `display_name`, is then sent as `null`.
- The index job and the content job write to the same documents, in different fields. Their `update` actions set `retry_on_conflict`, so that one does not fail the batch of the other. A `document_missing` answer to the content job counts as done: the file was deleted.
- After its bulk request, the search-index job reads the `content_md5` of the changed files in one `_mget`, with `_source_includes=content_md5` so that the texts are not sent back (`opensearch.Client.Mget` returns the whole `_source` today), and pushes one content job with the ids of the files of a supported type whose `md5sum` differs.
- The content jobs of an instance run one at a time, under a lock, as the index jobs do with `indexLockName`. For each file, the job skips it when its indexed `content_md5` already matches its `md5sum`, and drops its result when the `md5sum` changed during the extraction: a later job has the new version. So a file waiting in two jobs is extracted once, and an old text is never written last.
- The content job extracts the text, detects the language, and sends an `update` without upsert of `content`, `lang` and `content_md5`. A file deleted in the meantime is not created again.
- The update always sends every `content.<lang>` key and `content.und`, `null` except the one of the detected language. The job never needs the old language, and the text is never left in two fields.
- `content_md5` is `v1:<md5sum>`: the version of the extractor, then the md5sum of the file. It is written for the final results only: a text, no text, an encrypted file, a file over the size cap. So these files are not tried again at each change of their metadata.
- A temporary error (a Ghostscript timeout, a read error of the VFS) writes nothing and fails the job, which is retried, as `model/rag` does with `retryable`.
- Raising the version makes `search.Reset` extract every file again, with a better extractor for example. Without it, `Reset` finds each `content_md5` up to date and extracts nothing.
- In a context with the antivirus, the search-index job gives a file to the content job only when `CheckAntivirusAction` allows `ActionPreview` for it, and the content job checks again before it reads the file. Otherwise `content_md5` stays unset, so the file is extracted once its scan is clean. When a file gets a blocked status, its doc changes: the search-index job then sets its `content`, `lang` and `content_md5` to `null` in the same update.
- The purge of a deleted instance (`lifecycle/destroy.go`) is best effort, and its `_delete_by_query` skips a document that a content job updates at the same time (`conflicts=proceed`). So a content job checks that the instance is not being deleted before each write, the purge runs again after the timeout of a content job, and a failed purge is retried, not only logged. Names left behind were tolerated; the text of a deleted user is not.
- Existing instances get their content with `search.Reset`, which indexes all the files again. The pace of the content jobs is an open question of the ADR.

## Code map

| Where | What |
| --- | --- |
| `pkg/pdf/pdf.go` | `ExtractText` with Ghostscript |
| `model/search/extract.go` (new) | text by file type, limits |
| `model/search/indices.go` | `files_v2`: shards from the configuration, analyzers and fields from the table of languages |
| `model/search/index.go` | partial updates, push of the content jobs |
| `model/search/query.go` | content clauses, highlight, `rankingVersion` |
| `worker/` | the content worker |
| `web/files/antivirus.go` | the preview check, moved where the jobs can call it |
| `pkg/jsonapi/data.go` | let an object add to its `meta`: `newObjectMarshalling` only writes the revision there |
| `web/files/search.go`, `docs/files.md` | `meta.highlights` |
