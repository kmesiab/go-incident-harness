package worker

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

// prepareImage resolves the approved image and provisions only Git and explicitly configured packages before any worker credentials are introduced.
func prepareImage(ctx context.Context, image string, packages []string, uid, runID string) (string, string, error) {
	// Resolve the image ID, inspect volume metadata by that ID, then use only
	// that ID for subsequent probes, builds and worker creation.
	baseID, err := inspectWorkerImage(ctx, image)
	if err != nil {
		return "", "", err
	}
	image = baseID
	imageProvenance := "; image " + baseID
	installGit, err := needsGit(ctx, image, uid, runID)
	if err != nil {
		return "", "", err
	}
	if installGit || len(packages) > 0 {
		derived, err := preparePackages(ctx, baseID, packages, installGit)
		if err != nil {
			return "", "", err
		}
		derivedID, err := inspectWorkerImage(ctx, derived)
		if err != nil || derivedID != derived {
			return "", "", errors.New("derived worker image unavailable or declares persistent volumes")
		}
		image = derivedID
		names := append([]string(nil), packages...)
		sort.Strings(names)
		imageProvenance = "; derived image " + image + " from " + baseID
		if installGit {
			imageProvenance += " with mandatory Git baseline"
		}
		if len(names) > 0 {
			imageProvenance += "; operator-approved packages: " + strings.Join(names, ", ")
		}
	}
	return image, imageProvenance, nil
}

func inspectWorkerImage(ctx context.Context, image string) (string, error) {
	result, err := docker(ctx, contract.DefaultOutputBytes, "image", "inspect", "--format", "{{.Id}}", image)
	if err != nil || result.ExitCode != 0 || result.Truncated {
		return "", errors.New("cannot resolve worker image ID; build or pull trusted image before running")
	}
	id := strings.TrimSpace(result.Stdout)
	if !imageID.MatchString(id) {
		return "", errors.New("cannot resolve approved worker image ID")
	}
	// Inspect the immutable ID rather than resolving the mutable tag again.
	result, err = docker(ctx, contract.DefaultOutputBytes, "image", "inspect", "--format", "{{json .Config.Volumes}}", id)
	if err != nil || result.ExitCode != 0 || result.Truncated {
		return "", errors.New("cannot inspect worker image volumes")
	}
	if volumes := strings.TrimSpace(result.Stdout); volumes != "null" && volumes != "{}" {
		return "", errors.New("worker image must not declare persistent volumes")
	}
	return id, nil
}
