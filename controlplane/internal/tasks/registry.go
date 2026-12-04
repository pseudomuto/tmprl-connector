package tasks

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"buf.build/go/protovalidate"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/structpb"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// digestPattern is the data plane's rule for allowed images in
// heartbeat.proto: every image is pinned by digest.
var digestPattern = regexp.MustCompile(`^.+@sha256:[0-9a-f]{64}$`)

// maxManifestBytes caps a Job manifest. A manifest rides in a Temporal
// payload and a heartbeat response, so an oversized one is a kind bug to
// catch here rather than a failure to find downstream.
const maxManifestBytes = 262144

type (
	// Registry holds the kinds and the image each runs in. A kind without an
	// image is known but not available.
	Registry struct {
		kinds  map[string]Kind
		images map[string]string
	}
)

// NewRegistry returns a Registry of kinds, running each in the image
// images names for it. Every image must belong to a kind in kinds and be
// pinned by digest.
func NewRegistry(images map[string]string, kinds []Kind) (*Registry, error) {
	r := &Registry{kinds: make(map[string]Kind, len(kinds)), images: make(map[string]string, len(images))}
	for _, k := range kinds {
		r.kinds[k.Name()] = k
	}

	for name, image := range images {
		if _, ok := r.kinds[name]; !ok {
			return nil, fmt.Errorf("configuring the image for task kind %q: %w", name, ErrUnknownKind)
		}
		if !digestPattern.MatchString(image) {
			return nil, fmt.Errorf(
				"configuring the image for task kind %q: %q must be pinned by digest (repo@sha256:<64 lowercase hex>)",
				name, image,
			)
		}
		r.images[name] = image
	}
	return r, nil
}

// Available returns the kinds that have an image, sorted by name.
func (r *Registry) Available() []Kind {
	var out []Kind
	for name, k := range r.kinds {
		if r.images[name] != "" {
			out = append(out, k)
		}
	}
	slices.SortFunc(out, func(a, b Kind) int { return strings.Compare(a.Name(), b.Name()) })
	return out
}

// Image returns the image the kind runs in, or "" if it has none.
func (r *Registry) Image(kind string) string { return r.images[kind] }

// Prepare validates params for kind and builds the task's Job manifest.
// It returns ErrUnknownKind or ErrKindUnavailable for a kind that can't be
// used, and an *InvalidParamsError for params the kind rejects.
func (r *Registry) Prepare(kind string, params *structpb.Struct) (*Prepared, error) {
	k, ok := r.kinds[kind]
	if !ok {
		return nil, fmt.Errorf("preparing a %q task: %w", kind, ErrUnknownKind)
	}
	image := r.images[kind]
	if image == "" {
		return nil, fmt.Errorf("preparing a %q task: %w", kind, ErrKindUnavailable)
	}

	msg := k.NewParams()
	raw := []byte("{}")
	if params != nil {
		var err error
		if raw, err = protojson.Marshal(params); err != nil {
			return nil, fmt.Errorf("encoding %q task params: %w", kind, err)
		}
	}

	fields := msg.ProtoReflect().Descriptor().Fields()
	for name := range params.GetFields() {
		if fields.ByJSONName(name) == nil && fields.ByName(protoreflect.Name(name)) == nil {
			return nil, &InvalidParamsError{Reason: fmt.Sprintf("unknown parameter %q", name)}
		}
	}
	if err := (protojson.UnmarshalOptions{}).Unmarshal(raw, msg); err != nil {
		return nil, &InvalidParamsError{Reason: "a parameter has the wrong type or value"}
	}
	if err := protovalidate.Validate(msg); err != nil {
		return nil, invalidFrom(err)
	}

	job, err := k.Job(msg, image)
	if err != nil {
		return nil, fmt.Errorf("building the job for a %q task: %w", kind, err)
	}
	job.TypeMeta = metav1.TypeMeta{APIVersion: "batch/v1", Kind: "Job"}

	manifest, err := json.Marshal(job)
	if err != nil {
		return nil, fmt.Errorf("encoding the job for a %q task: %w", kind, err)
	}
	if len(manifest) > maxManifestBytes {
		return nil, fmt.Errorf(
			"building the job for a %q task: manifest is %d bytes, over the %d byte limit",
			kind, len(manifest), maxManifestBytes,
		)
	}
	images := jobImages(job)
	for _, image := range images {
		if !digestPattern.MatchString(image) {
			return nil, fmt.Errorf(
				"building the job for a %q task: image %q must be pinned by digest (repo@sha256:<64 lowercase hex>)",
				kind, image,
			)
		}
	}
	canonical, err := protojson.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("encoding %q task params: %w", kind, err)
	}

	return &Prepared{
		Kind:        kind,
		Params:      canonical,
		Manifest:    manifest,
		Images:      images,
		Permissions: k.Permissions(),

		TemporalAccess: k.TemporalAccess(),
	}, nil
}

// invalidFrom turns a protovalidate failure into a reason that names the
// fields and rules violated, and nothing else.
func invalidFrom(err error) error {
	var ve *protovalidate.ValidationError
	if !errors.As(err, &ve) {
		return &InvalidParamsError{Reason: "the parameters are invalid"}
	}

	reasons := make([]string, 0, len(ve.Violations))
	for _, v := range ve.Violations {
		field := protovalidate.FieldPathString(v.Proto.GetField())
		reasons = append(reasons, strings.TrimSpace(field+": "+v.Proto.GetMessage()))
	}
	return &InvalidParamsError{Reason: strings.Join(reasons, "; ")}
}

// jobImages returns the images the Job's pod runs, each once, init
// containers first, in first-seen order. The control plane gates a task on
// the site's allowlist covering these, and the operator checks every
// container the same way, so the two must agree.
func jobImages(job *batchv1.Job) []string {
	spec := job.Spec.Template.Spec

	var images []string
	add := func(image string) {
		if !slices.Contains(images, image) {
			images = append(images, image)
		}
	}
	for _, c := range spec.InitContainers {
		add(c.Image)
	}
	for _, c := range spec.Containers {
		add(c.Image)
	}
	for _, c := range spec.EphemeralContainers {
		add(c.Image)
	}
	return images
}
