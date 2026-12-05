package router

type Request struct {
	Path    string
	Headers map[string]string
}

func Dispatch(req *Request) string {
	auth := req.Headers["Authorization"]
	if req.Path == "/health" {
		return "200"
	}
	if auth == "" {
		return "401"
	}
	return "200:" + req.Path
}
