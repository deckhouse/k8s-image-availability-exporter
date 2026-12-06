# Contributing

## Development

```bash
make test        # Go tests
make lint        # golangci-lint
make chart-test  # helm-unittest tests of the chart
make docs        # regenerate the chart README (required after changes to values.yaml or Chart.yaml)
```

The Go version is the `toolchain` directive in `go.mod` (used by CI and the Dockerfile): `go mod edit -toolchain=go1.27.5`.

## Releasing

Push a tag (`git tag v0.20.0 && git push origin v0.20.0`) or run the CI workflow manually
(Actions → CI → Run workflow) with the version, e.g. `0.20.0`: the manual run creates the tag.
The chart and app versions are taken from the tag (`Chart.yaml` keeps `0.0.0`; an unreleased chart
installed from git uses the `edge` image).

CI pushes the image to Docker Hub and the chart to `oci://ghcr.io/bilkoua/charts`, and creates a GitHub release.
A tag with a suffix (`v0.20.0-rc.1`) makes a pre-release and does not move `latest`.
If a release fails half-way, use "Re-run failed jobs".

Images are scanned with [Trivy](https://trivy.dev); results are in the Security tab and the CI run summary
and do not block publishing. Accepted CVEs go to `.trivyignore`.

CI secrets: `DOCKERHUB_USERNAME`, `DOCKERHUB_TOKEN`.

### Artifact Hub

Artifact Hub indexes the chart from GHCR. One-time setup:

1. Make the `charts/k8s-image-availability-exporter` package in GHCR public.
2. Add a *Helm charts* repository in Artifact Hub with the URL
   `oci://ghcr.io/bilkoua/charts/k8s-image-availability-exporter`.
3. Optional (verified publisher): set the `ARTIFACTHUB_REPOSITORY_ID` repository variable.
