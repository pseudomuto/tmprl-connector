package dex

// The encoder, decoder, validator, and issuer check are unexported because
// only this package's write and read paths may use them; tests reach them
// through these aliases.
var (
	EncodeConfig    = encodeConfig
	DecodeConnector = decodeConnector
	CheckIssuerHost = checkIssuerHost
)

// Validate runs spec's validation, as every write does.
func Validate(spec ConnectorSpec, requireSecret bool) error {
	return spec.validate(requireSecret)
}
