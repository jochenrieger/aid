package state

// The setup choices and the personal Work organization are two more private
// documents of the names file's kind: the same primitive, checks, errors and
// replacement sequence, each with its own file name, temp name and limit.
// Neither opener creates a file: a missing document is revision 0.

const (
	SetupName     = "setup.json"
	SetupTempName = "setup.json.tmp"
	// SetupSizeLimit bounds setup.json for the reader and the writer.
	SetupSizeLimit = 2 << 20

	WorkOrganizationName     = "work-organization.json"
	WorkOrganizationTempName = "work-organization.json.tmp"
	// WorkOrganizationSizeLimit bounds work-organization.json for the reader
	// and the writer.
	WorkOrganizationSizeLimit = 1 << 20
)

// OpenSetup is OpenNames for setup.json.
func OpenSetup(directory string) (*NamesFile, error) {
	return openDocument(directory, SetupName, SetupTempName, SetupSizeLimit)
}

// OpenWorkOrganization is OpenNames for work-organization.json.
func OpenWorkOrganization(directory string) (*NamesFile, error) {
	return openDocument(directory, WorkOrganizationName, WorkOrganizationTempName, WorkOrganizationSizeLimit)
}
