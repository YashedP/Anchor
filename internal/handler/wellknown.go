package handler

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/authtoken"
)

// JWKSPath is fixed by convention so other services can find the keys.
const JWKSPath = "/.well-known/jwks.json"

// discoveryCacheControl lets verifiers cache keys briefly; rotation keeps a
// retired key published far longer than this.
const discoveryCacheControl = "public, max-age=300"

type tokenDiscovery interface {
	Issuer() string
	JWKS() []byte
}

var _ tokenDiscovery = (*authtoken.Service)(nil)

// WellKnownHandler publishes what other services need to verify access tokens
// offline. Its paths are fixed by RFC 8414 and convention, outside /v1.
type WellKnownHandler struct {
	tokens tokenDiscovery
}

func NewWellKnownHandler(tokens tokenDiscovery) *WellKnownHandler {
	return &WellKnownHandler{tokens: tokens}
}

// jwkSetDocument documents the JSON Web Key Set shape.
type jwkSetDocument struct {
	Keys []jwkDocument `json:"keys"`
}

// jwkDocument documents one public verification key. kty AKP keys (ML-DSA-44)
// carry pub; EC keys carry crv, x, and y; RSA keys carry n and e.
type jwkDocument struct {
	KeyType   string `example:"AKP"                                         json:"kty"`
	KeyID     string `example:"rFp6ZQ0V8f1b2Wn7l3cD9uE4hG5jK6mN7pQ8rS9tU0w" json:"kid"`
	Algorithm string `enums:"ML-DSA-44,ES256,RS256"                         json:"alg"`
	Use       string `example:"sig"                                         json:"use"`
	Public    string `json:"pub,omitempty"`
	Curve     string `json:"crv,omitempty"`
	X         string `json:"x,omitempty"`
	Y         string `json:"y,omitempty"`
	Modulus   string `json:"n,omitempty"`
	Exponent  string `json:"e,omitempty"`
}

// authorizationServerMetadata lists only what is true: this API issues access
// tokens and publishes keys, but has no authorize or token endpoint.
type authorizationServerMetadata struct {
	Issuer                 string   `example:"https://api.example.com"                       json:"issuer"`
	JWKSURI                string   `example:"https://api.example.com/.well-known/jwks.json" json:"jwks_uri"`
	ResponseTypesSupported []string `json:"response_types_supported"`
	GrantTypesSupported    []string `json:"grant_types_supported"`
}

// JWKS returns the access-token verification keys.
//
//	@Summary		Get access-token verification keys
//	@Description	Returns the JSON Web Key Set used to verify access tokens offline: the active signing key and any retired keys still accepted during a rotation. Select the key by the token's kid and use only that key's alg.
//	@Tags			discovery
//	@Produce		json
//	@Success		200	{object}	jwkSetDocument
//	@Router			/.well-known/jwks.json [get]
func (h *WellKnownHandler) JWKS(w http.ResponseWriter, r *http.Request) error {
	// Decoding into the documented type keeps the response exactly the
	// published contract: only public members can pass through.
	var document jwkSetDocument
	if err := json.Unmarshal(h.tokens.JWKS(), &document); err != nil {
		return fmt.Errorf("decode JWKS: %w", err)
	}

	w.Header().Set("Cache-Control", discoveryCacheControl)
	api.WriteJSON(r.Context(), w, http.StatusOK, document)

	return nil
}

// AuthorizationServerMetadata returns RFC 8414 metadata for the token issuer.
//
//	@Summary		Get authorization server metadata
//	@Description	Returns RFC 8414 metadata naming the access-token issuer and its JWKS URI. There is no authorize or token endpoint, so the supported response and grant types are empty.
//	@Tags			discovery
//	@Produce		json
//	@Success		200	{object}	authorizationServerMetadata
//	@Router			/.well-known/oauth-authorization-server [get]
func (h *WellKnownHandler) AuthorizationServerMetadata(w http.ResponseWriter, r *http.Request) error {
	issuer := h.tokens.Issuer()

	w.Header().Set("Cache-Control", discoveryCacheControl)
	api.WriteJSON(r.Context(), w, http.StatusOK, authorizationServerMetadata{
		Issuer:                 issuer,
		JWKSURI:                issuer + JWKSPath,
		ResponseTypesSupported: []string{},
		GrantTypesSupported:    []string{},
	})

	return nil
}
