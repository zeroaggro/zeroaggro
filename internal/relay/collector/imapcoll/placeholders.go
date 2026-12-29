package imapcoll

// Built-in template placeholders. Named regex groups add more per rule.
const (
	phFrom    = "from"
	phSubject = "subject"
	phDate    = "date"
	phFolder  = "folder"
)

var builtinPlaceholders = []string{phFrom, phSubject, phDate, phFolder}

func isBuiltin(name string) bool {
	for _, b := range builtinPlaceholders {
		if b == name {
			return true
		}
	}
	return false
}
