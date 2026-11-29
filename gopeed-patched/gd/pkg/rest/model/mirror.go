package model

// mirror.go holds the request/response bodies of the mirror endpoints.

// MirrorCandidatesReq is the body of POST /api/v1/mirrors/{provider}/candidates.
type MirrorCandidatesReq struct {
	URL string `json:"url"`
}

// MirrorCandidatesResp always keeps the official URL first.
type MirrorCandidatesResp struct {
	URLs []string `json:"urls"`
}
