# Schedule reminders

`nebula.ts` runs `build.ts` every hour with the default reminder and at
09:00 UTC on weekdays with “Review the build queue”. From this directory,
preview the weekday schedule with just the `nebula` CLI. The CLI includes
the runtime SDK.

```sh
nebula describe
nebula check --trigger weekdays --event '{}'
nebula dev build.ts --fixtures fixtures.json --once
```

`check` validates the trigger's input mapping. `dev` uses the matching
message in `fixtures.json`. Drop `--once`, edit the fixture and save to
try another message. Type `quit` to exit.

## Run once or start the scheduler

```sh
nebula run build.ts
nebula serve --project .
```

The first command logs “Time to stretch!” to stderr and prints JSON to
stdout. The second activates both schedules. Open **Triggers** at
http://127.0.0.1:7331 to preview or pause a schedule. Edit `nebula.ts` to
change the schedule or its message. Stop the server with Ctrl+C.

## Optional: type-check and test

`build.test.ts` simulates the weekday trigger and checks the logged message.

Use Node.js 22.18+ and the local SDK tarball from the same build as your
CLI. To make the tarball from source, run `npm ci` and `npm run pack:sdk`
in the Nebula checkout. Then run these commands here, substituting the
path to your tarball:

```sh
npm install --save-dev /path/to/nebula-sdk-0.1.0.tgz
npm run check
npm test
```
