# Getting-started film and page screenshots

`record.sh` records `site/media/aid-getting-started.mp4` (with its poster) and
refreshes the dark screenshots in `site/assets/` and `docs/images/`.
It downloads the release named in the install command or the version you pass.

```sh
site/film/record.sh v1.0.0-rc.1
```

It needs Node with this checkout's `npm install` (Playwright and Chromium) and
`ffmpeg`. It runs a throwaway AID on ports 43160 and 43150 with its own state
under `.agent-runtime/film/`, and leaves an installed AID alone. For the take it
creates sample projects in `~/Developer`, which the setup walkthrough suggests
first, and removes them afterwards. It refuses to run if `~/Developer` already
exists. The film masks the home path, other folder suggestions and the live
listener count. After setup, the recorder groups the sample projects, selects
cards and saves five favourites in the temporary instance. The tour adds
three more. The stills check the tab counts against the published example.

The video is not committed. Publish it with the page.

## Publish the page

`site/deploy.sh` checks that `main` is clean and in step with `origin`, then
lists what it would publish. `site/deploy.sh --push` replaces the public
repository's `gh-pages` branch with one commit holding the page and the film,
served at <https://jochenrieger.github.io/aid/>. Public `main` is not touched,
so the page can change between releases. Only files that changed are
uploaded; if nothing changed, nothing is published.
