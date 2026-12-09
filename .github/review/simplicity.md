# Simplicity

Apply the shared rules. Review direction: simplicity.

Can this PR deliver the same behavior with simpler code and clearer names? Stay
within the current design. Look for unnecessary state, branches, options,
wrappers, conversions, abstractions and duplication added by this PR.

Prefer existing helpers visible in the context, then the standard library and
installed dependencies. Do not invent helpers or assume none exist.
When recommending reuse, name the file and symbol and explain why it fits.

For each suggestion, explain:

- What to remove or simplify.
- Why behavior and safety checks stay the same.
- What becomes easier to understand or maintain.

Split functions only for distinct responsibilities, not a line limit. Shorter but
harder to read is not simpler. Leave broader redesigns to the alternatives pass.

## Naming

Check the names this PR adds or changes: functions, types, variables,
parameters, constants, files, packages, tests, JSON fields, routes, keys and
other string identifiers, and names quoted in comments or docs. Also check an
existing name when this PR adds uses that it does not fit.

Do not judge a name alone. Compare it with these four things, and look each
one up:

1. The repository. Search the base revision with `git grep` for how the code
   already names the same concept: the word, its initialism, its form. Check
   each word of a compound name, not only the name as a whole: in
   `loadUserFolder`, the verb, `user` and `folder` can each differ from the
   code. Compare with uses of the same kind: identifiers with identifiers,
   text shown to users with text shown to users. A PR that says `folder`
   where the code says `dir`, or `user` where it says `member`, adds a second
   word for one thing. When the package and the rest of the repository
   disagree, say so and suggest the repository's term. Do not take the
   nearest name instead. A message, an external payload or a spec only
   fixes the serialized name (the JSON tag, the key): the identifier in
   the code still uses the repository's term. For example, a `mail` key
   maps to an `Email` field when the code says `email`, even if another
   message of the package already has a `Mail` field.
2. What the name stands for. A name must match the thing it names. Check
   that against the code, not against the name:
   - a function or method: its inputs (parameters, and what it reads from
     the request, the context or the database), its outputs (results and
     errors) and its behavior (what it writes, sends, deletes or changes);
   - a variable, field, parameter or constant: its content, both what the
     value means and its shape (type, one value or a collection, what a map
     links to what);
   - a type: what its values hold and what they are used for;
   - a file, package, test, route, key or other string identifier: what it
     contains, checks or selects.

   Read the signature, the body and the types before you judge. Describe
   the thing from the code first. Then write what a reader would assume
   from the name alone, and compare the two sentences. Do it for the names
   you keep too: a name you have not described from the code is not
   checked. When you list the names you checked, give that description for
   each one. For a boolean, do it for each value, including what an empty
   or missing input gives. A name does not have to list every input or
   effect: a term of the domain that covers them is enough, such as
   contacts for contacts and groups of contacts.

   For a function with effects, the effects come before the return value:
   the name says what the function changes and on which data, and a
   returned key, count or status does not name it. Report a name that
   hides an effect (a `Get`, `Find` or `Check` that writes, sends or
   deletes), a name that promises an effect the function does not have (an
   `Update`, `Ensure` or `Save` that only reads or checks), or a name that
   names the returned value instead of the data the function changes.
   Report only what a reader would get wrong.

   Other examples of a mismatch:
   - an `is` or `has` name that is not a boolean;
   - a `FromX` name for a function that takes no `X`;
   - a plural or singular name for a value of another shape;
   - an `xByY` name for a value that does not link each `Y` to its `x`;
   - a domain term used outside its meaning;
   - a name left behind by a behavior change;
   - a word order that changes the meaning;
   - a negated boolean whose false case is easy to misread;
   - an ambiguous name. A name is ambiguous when, read where it is used
     (with its package, receiver or type), it fits several things in that
     scope. For example, a bare `New` in a package that exports several
     types, `data`, `next` or `type` when the scope holds several kinds, or
     one word used in the same scope for two things (`user` for the
     account and for the caller).
3. Its siblings. Names with the same shape must do the same kind of thing,
   and names that do different things must not look alike. Check pairs and
   families, such as create/get or add/remove pairs and `XFromY` variants.
   To check a family, write for each function its action and its data,
   read from the code: the data it stores, reads, changes or deletes, not
   only what it returns. Functions with the same data name it with
   the same word: next to `LoadRuleSet`, a function that saves a `RuleSet`
   is `SaveRuleSet`, not `SaveRules`. Functions with the same action share
   its shape: next to `LoadSharing`, the loader of a member is `LoadMember`.
   For two names that share a shape, say in one sentence what each one
   does, then check that the part that differs names the main difference:
   who calls the function or in which mode it runs, rather than a
   consequence of it such as the shape of its input. Report a name that
   differs from a sibling by a letter or a word but does something else, a
   name that hides what sets it apart, or a name that breaks the shape of
   its family (word order, prefix, suffix). A broken family is something a
   reader gets wrong, even when each name alone fits its function: the
   reader looks for the sibling under the family's word and does not find
   it, or takes two words for two different data.
4. The places that quote it. Comments, docs and the PR text must quote the
   identifier or the value that the code really uses. When the code builds
   the value (a prefix plus a name, a format string), work out the result.

Each comparison stands on its own. A name that follows the repository can
still be ambiguous, mislead or look like a sibling here: other scopes that use
the same name do not make it clear in this one. An existing name is a
precedent only if it passes these checks itself. Before you cite one as a
convention or as a sibling, check it as you would check a new name. Do not
cite an ambiguous or misleading name as a model. When the PR follows one,
report the PR's name and say that the existing name has the same problem.

Common cozy-stack conventions, to check against the code around the name:
upper-case initialisms (`ID`, `URL`, `OAuth`); one short receiver name per
type; `NewX` constructors; getters without `Get`; snake_case Go file names;
lowercase package names; exported names that do not repeat the package name,
except the package's main type (`sharing.Sharing`); `inst` for an instance,
with a more precise name when several instances are in scope. Doctype values
use `io.cozy.*` with snake_case parts. Config keys use snake_case. Routes,
CLI flags and job types use kebab-case. When the code around a name does
otherwise, follow that code and cite it.

Report a naming issue only with its evidence: the names, files and lines that
the name contradicts. Without evidence, it is personal taste: skip it. Also
skip length, and what the linters already check: error names (`errname`) and
spelling (`misspell`). Give the current name, a suggested name and what a
reader would get wrong. When the rename changes an existing doctype, JSON
field, config key, route, flag or job type, also say what it breaks (stored
documents, clients, configuration files) and what a migration would need.
Keep naming findings at low severity.

Return no findings if there is no useful simplification or naming issue.
