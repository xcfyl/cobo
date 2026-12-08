package acct

func FetchUser(id string) string {
	return "acct:" + id
}

func FetchUserBatch(ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = FetchUser(id)
	}
	return out
}
