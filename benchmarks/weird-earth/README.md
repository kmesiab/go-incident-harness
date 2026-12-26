# Weird Earth model comparison

Both configurations start without a checkout, use the same task, and write
to separate SQLite databases.

Build the worker on a Docker host with an `incident-diagnostics` network
that can reach GitHub and the configured package repositories. Supply
`OPENROUTER_API_KEY` through the host environment and set a provider spend cap.

```sh
make build browser-image
task='Repository: https://github.com/kmesiab/weird-earth. A bug was reported where the model’s thoughts aren’t synced up with the display. Find the root cause and propose a patch.'
./bin/incident run --config benchmarks/weird-earth/glm.yaml --task "$task"
./bin/incident run --config benchmarks/weird-earth/muse.yaml --task "$task"
```
