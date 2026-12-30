# Check the model your agent uses

The [first example](../README.md#try-it-locally) uses catalogs that KTurbine
can compare directly. A provider’s own download has a different format.
Run these commands from the source directory after building the program.

## Import a saved download

Use a complete, unfiltered snapshot. The examples below are fictional.
Try each importer to see the JSON it writes to the terminal.

```bash
./kturbine market-import models.dev testdata/models.dev.json
./kturbine market-import openrouter testdata/openrouter.json
```

[models.dev](https://github.com/anomalyco/models.dev#api-reference) supplies
provider and model IDs, text token prices, named reasoning levels, tool and
reasoning support, context size and sometimes a shared model ID.
[OpenRouter](https://openrouter.ai/docs/guides/overview/models) keeps its
own full IDs under `openrouter`. Its importer reads base text rates,
deprecation dates, context size and supported parameters. Dynamic rates and
unnamed reasoning levels stay unknown. A single page of a longer list is incomplete.

## Make a shortlist offline

This example uses a fresh directory so a failed import cannot truncate a
catalog you wanted to keep. The shell opens a file after `>` before it starts
the program. Use a new path every time.

```bash
day=$(mktemp -d)
./kturbine market-import models.dev testdata/models.dev.json > "$day/catalog.json" &&
  ./kturbine market-candidates testdata/rules.json "$day/catalog.json"
```

Look for `next` under `test`. It is a newer model from the same fictional
provider at the same listed rates. The command starts no tests and makes no
change to your agent. The other groups are `recommend` for options needing
access or review and `rejected` with reasons. Warnings cover missing models,
retirement dates, unavailable rates and missing reasoning levels.

To check your agent, copy [rules.json](../testdata/rules.json). Set `inUse` to
the exact provider and model IDs in the converted file. Include any fallback
and optionally the `levels` you need. Replace the illustrative usage with your
own typical token counts. Keep all four kinds, with positive input and output.
Choose the required `contextTokens` and the minimum fractional `saving`.

- `plans` lists providers covered by your current plans. `reviewed` lists
  others whose terms and data handling you accept. Use `avoid` for a provider
  or a provider and model to exclude.
- Tools, reasoning, sufficient context, a comparable public price and no end
  date are required. A newer model from the same provider can qualify at equal
  cost. A successor to a retiring model gets priority even if dearer.
- The highest price tier starting strictly below the required context applies.
  Missing rates stay unknown. Only use `paidAsInput` for cached or written
  tokens when the provider confirms that billing rule. Explicit zero rates
  are preserved. An entirely free reference cannot establish a saving.
- Optional `planModelLines` groups verified versions at one provider. Within
  a line, a clearly newer test candidate can replace an older one at equal
  or lower cost. Recommendations with the same `canonicalModelId` prefer the
  cheapest eligible reviewed seller, then the maker, then the cheapest seller.

## Compare days

Convert two complete downloads from the **same source** separately. Give
`market-changes` the older converted file first, as in the README. Each file
is a JSON array with a `provider` and `model` for each entry.
A missing entry calls for a source check. A stated retirement date is separate.
An omitted field means unknown. A published `false` means the capability
is explicitly absent.
An empty `longPrices` array means the catalog checked for long-request
price tiers and found none. Tier comparisons require observations in both
catalogs. Base rates are compared even when a catalog omits `longPrices`.

## Keep a daily copy

For a networked run, prepare your own reviewed `rules.json` with a current
models.dev model. Choose a writable directory and reserve `last.json` and
`last.json.new` for the updater. Keep your rules and other data elsewhere.

```bash
./kturbine market-update rules.json last.json
```

Run it once on each day you want to check. It fetches models.dev only.
On the first successful run it saves a baseline. Later reports compare with
the last good catalog. A failed fetch, invalid data or no comparable model
in use leaves that file unchanged. Check the exit status and `problem`
before treating the report as current.

If more than a fifth of the models disappear or more than half change price,
the update stops. Verify the source first. If the change is genuine, keep
the old file and use a new filename to start a fresh baseline.
