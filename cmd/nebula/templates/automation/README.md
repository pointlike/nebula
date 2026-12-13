# Schedule reminders

Inspect the inputs and check the weekday schedule without starting a server:

```sh
nebula describe
nebula check --trigger weekdays --event '{}'
nebula dev build.ts --fixtures fixtures.json --once
```

`check` validates the trigger's input mapping. `dev` previews the same
message using `fixtures.json`. Drop `--once` and edit the fixture to try
different reminders.

Run the default reminder once, then start the scheduler:

```sh
nebula run build.ts
nebula serve --project .
```

`nebula.ts` schedules the default reminder every hour and a different message
at 09:00 UTC on weekdays. Open **Triggers** at http://127.0.0.1:7331 to
preview or pause a schedule. Edit `nebula.ts` to change it.

Optional: install editor types and simulate a scheduled run with Node.js 22.18+.
For an unpublished SDK, use `npm install -D /path/to/nebula-sdk-0.1.0.tgz`
instead of `npm install` (create it with `npm run pack:sdk` in the Nebula checkout).

```sh
npm install
npm run check
npm test
```
