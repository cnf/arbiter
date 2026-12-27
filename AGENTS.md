# Working in this repo

- Run builds, tests and commits inside `devenv shell`.
- After changing Go imports or adding a package, and before calling Go work
  done, run `devenv shell --no-tui -- arch-check` and report the result. It
  checks the import rules in `pitlord.json`.
- When a rule fails, fix the import. Do not loosen the rule without asking.
- Before changing a function used from other files, look up its callers:
  `warlock find <name>`, then `lexicon refs <selector>`. Read the source before
  relying on the answer. Skip this for single-file edits.
