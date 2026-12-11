package serve

// Pending for helper-credentials (PORT.md section 8): serve-render implements this with the
// same signature and deletes this file.

// Describe is describe(copy): what the dashboard shows (the recipe, and for Docker setups
// the services and the port plan). The recipe operation's dry run calls it with
// "/nonexistent", as the Python does.
func Describe(copy string) any {
	panic("not ported yet: serve.Describe")
}
