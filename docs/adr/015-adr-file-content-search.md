# ADR: Search in the content of files

## Status

Proposed

## Date

2026-12-04

## Context

The server-side search ([ADR 008](008-adr-server-side-file-search-v2.md)) finds files and folders by their name. Users also want to find a file by the words inside it.

For that, the stack needs the text of each file, a place to index it, and a query that matches it.

- We do not want a new service to deploy for the first version. The stack image already ships Ghostscript, and OpenSearch is already there for the names.
- A drive holds many file types: PDF, office documents, text files, notes.
- Users write in several languages. A search for "invoice" should find "invoices", and the same for the forms of a verb.
- The permission model of ADR 008 must stay: who can find a file by its name can find it by its content, and nobody else.

The measures behind the choices below, the mapping and the query are in the [implementation notes](015-file-content-search-implementation.md). They replace the content mapping sketched in section 6.1 of the [ADR 008 research](008-opensearch-architecture-research.md).

## Decision

- The stack extracts the text of the files itself, in a job. There is no new service.
- The text is stored in the search document of the file, in the files index of ADR 008. ADR 015 adds `lang`, `content_md5` and `content` to the fields that ADR 008 lists for a file. The permission filter of the query does not change.
- The files index gets a new version, `files_v2`, with a number of shards read from the configuration.
- The text is indexed in a field of its language, with a stemmer. The stack detects the language.
- `POST /files/search` matches the names and the content in one ranked list. A match on the name is boosted.

### Flow

```mermaid
sequenceDiagram
  participant C as CouchDB changes feed
  participant I as search-index job
  participant X as content job
  participant O as OpenSearch
  C->>I: file created, renamed, moved or changed
  I->>O: update the metadata (name, folder, trashed...)
  opt files with a new md5sum and a supported type
    I->>X: push one content job for these files
  end
  X->>X: extract the text, detect its language
  X->>O: update the content of the document
```

- The metadata is indexed first. A file is found by its name before its text is extracted.
- The text is extracted again only when the md5sum of the file changes. A rename or a move does not read the file.
- Deleting the search document of a file deletes its text with it.
- Deleting an instance must leave none of its text behind: the content jobs stop for it, and its search documents are purged a second time once a running content job can no longer write.

### Extracting the text

| File type | How |
| --- | --- |
| Text, Markdown, CSV, source code | read as is |
| Cozy notes (`.cozy-note`) | their plain text |
| Docs notes (`.docs-note`) | read as is |
| PDF | Ghostscript `txtwrite` (Ghostscript is already in the image) |
| docx, xlsx, pptx, odt, ods, odp | unzip, keep the text of the content XML (Go standard library) |
| HTML | tags stripped (`golang.org/x/net/html`, already a dependency) |

- At most 1 MB of text is kept per file, as the ADR 008 research recommends.
- Not extracted in this version: legacy Office files (doc, xls, ppt), scanned PDFs and images (no OCR), encrypted files. These files are still found by their name.
- In a context with the antivirus, a file is extracted only when its preview is allowed. A file that gets blocked later loses its text at the next index job.

### Indexing per language

- English, French, Spanish, German, Italian (the locales of the stack) and Russian are stemmed. Each has a field `content.<lang>` with the Snowball stemmer of OpenSearch, and a sub-field `content.<lang>.exact` with the words as written.
- Vietnamese words do not change form, so there is nothing to stem. Vietnamese text goes to `content.und`, with the words as written. So does the text of any other language, and the text whose language is not detected reliably.
- All the fields ignore case and accents, as the names do.
- The detected language is stored in a `lang` field. Adding a stemmed language later only touches the documents of that language.

### Query

Three clauses on the content are added to the name clauses of today:

- all the words of the query, in any of their forms (stemmed fields);
- all the words as written, the last one as a prefix when it has 3 characters or more: the word being typed;
- the exact phrase, which ranks higher.

Each language field analyzes the query with its own stemmer, so the language of the query is never guessed.

The name clauses are boosted, so a file found by its name usually comes first. It is not a strict rule: a rare word in the content can rank above a weak partial match on a name.

The content does not match inside words ("port" does not find "report"), unlike the names. See the alternatives and the open questions.

### A new version of the index

- The stemmers are new analyzers, and an analyzer cannot be added to an open index. Closing `files_v1` to add them would stop the search and the indexing of every instance.
- `files_v1` has one shard. With the content, the index is about 13 times bigger: around 105 GB at 10 million files, where the ADR 008 research asks for shards of 10 to 30 GB. So the number of shards of `files_v2` comes from the configuration.
- The checkpoints of the index job are named after the index. A new index is then never taken for up to date, and a process that still runs the old code during a deploy keeps writing whole documents to `files_v1`, not to `files_v2`.
- The release moves the reads and the writes to `files_v2`. Each instance fills it from scratch at its next index job, or at once with `search.Reset`; until then, its results are incomplete. Search is not enabled in production yet, so no user sees that. `files_v1` is then deleted.

## Alternatives considered

- **Apache Tika as a sidecar.** It reads more types (legacy Office, OCR with Tesseract). Not now: it is a new service to deploy and run. It can replace the extractors later without changing the index.
- **The `ingest-attachment` plugin of OpenSearch** (Tika inside OpenSearch). Files travel as base64 in JSON, the parsing load and its failures land on the search nodes, and a plugin must be installed.
- **The text extracted by the RAG server.** Search would need the RAG deployed everywhere, and an API to get the text back.
- **Go libraries for PDF in the stack process.** The pure Go ones are weaker than Ghostscript, and the MuPDF bindings need cgo.
- **`pdftotext` (poppler-utils) for PDF.** It only reads PDF, and it is one package to add to the image, not a service. It is not compared with Ghostscript yet: see the open questions.
- **One content field for all languages, with no stemmer.** 21% smaller, but plural and verb forms do not match.
- **A stemmed sub-field of every language on every document.** No language detection, but each text is indexed seven times.
- **A second index for the content.** Each search needs two queries, or the fields of the permission filter are copied there, and then trashing or moving a file rewrites its text as well.
- **The text in a child document** (a `join` field). A change of the metadata would not index the text again. But each search becomes a join between the files and their texts, which is slower and harder to rank. To look at again if the metadata updates are too slow in the load test.
- **N-grams on the content, as for the names.** Measured in the notes:
  - 3-4 grams double the index;
  - trigrams without positions cost 5%, but return up to 10 times more files than really contain the text;
  - trigrams with positions are exact and cost 50%. This one is left as an open question.

## Consequences

- The index grows from about 0.8 KB to about 25 KB for a file with text: about 10.5 GB per million files when 40% of them have text. This is what the ADR 008 research expected.
- The text of the files is stored a second time, in OpenSearch. Its disks and backups now hold user content, not only names.
- The search-index job must stop replacing whole documents: a rename would erase the text. It sends partial updates.
- A partial update still indexes the whole document again. Changing the metadata of 500 files with text takes about 1 s, against about 50 ms for names only, and more for long texts. Trashing or restoring a big folder is the heavy case. An update that changes no value costs nothing.
- The first indexing of an instance reads every supported file once. It is slow and uses CPU, so it must be paced.
- A file copied by a sharing is extracted and stored once per instance that holds a copy.
- Regular plurals and verb forms match. Irregular verbs do not ("went", "était"). German verbs and compound words match poorly.
- Vietnamese is indexed by syllable: "hóa đơn" matches a file with both syllables, and the files with the phrase rank first. Without accents, "hoa don" matches too, with other words that share the same letters.
- The stack gets one new dependency, to detect the language.
- The ranking changes, so the cursors of the old ranking are refused once (`rankingVersion`).

## Open questions

### How does the API return the highlights?

The UI needs to show where a file matched: a snippet of the text, with the matched words marked. The [first version of ADR 008](008-adr-server-side-file-search.md) already asks for "highlight positions, not untrusted HTML".

Proposal: each result gets its snippet in the JSON:API `meta`, which is empty today, as plain text with the ranges to mark:

```json
{
  "type": "io.cozy.files",
  "id": "9152d568-7e7c-11e6-a377-37cbfb190b4b",
  "attributes": { "name": "Bookkeeping.pdf", "...": "..." },
  "meta": {
    "highlights": [
      {
        "field": "content",
        "text": "Sales and purchases usually have invoices or receipts.",
        "ranges": [[33, 8]]
      }
    ]
  }
}
```

To settle with the front teams:

- Ranges on plain text, as above, or text with `<em>` tags? Tags are simpler to produce, but the UI must then render HTML that comes from a user file.
- The unit of a range: UTF-16 code units, as JavaScript strings count, or code points?
- How many snippets per file, and how long? The proposal is one snippet of about 150 characters.
- Do the matches in the name come the same way (`"field": "name"`)?
- Is the content searched for every client, or only when the request asks for it? A file picker or an autocomplete may want the names only.
- Is `highlights` enough for the UI to say "found in the content", or does it need an explicit field?

### Other questions

- Do we want matches inside words in the content? Trigrams with positions cost 50% more disk and 1.5 times the indexing time.
- Which limits: the largest file we read, the time given to Ghostscript for one PDF?
- Is 1 MB of text per file the right cap? It sets the size of the index, the cost of a metadata update (about 130 ms for a text of 1 MB) and the time of a highlight (3 to 8 s for a page of 100 hits of 1 MB each). With a cap of 100,000 characters, the end of a long document is not searched.
- How fast may the first indexing read the files of the existing instances, and is content search enabled per instance or per context first?
- Is it fine for every context to store the text of the files in OpenSearch (on-premise, encryption at rest)?
- Legacy Office files and scanned documents are not searched. Do we accept that, or plan the OnlyOffice conversion API or Tika?
- Ghostscript `txtwrite` is not validated yet on real PDFs. Before choosing, compare it with `pdftotext` on the same files: quality, speed, memory.
