package acct

func HandleProfile(id string) string {
	return "profile=" + FetchUser(id)
}

func HandleAudit(id string) string {
	return "audit=" + FetchUser(id)
}
