// Separate module so the spf13/pflag dependency does not enter the
// dependency closure of plain fastconf users.
module github.com/fastabc/fastconf/integrations/cli/pflag

go 1.26.0

require (
	github.com/fastabc/fastconf v1.10.0
	github.com/spf13/pflag v1.1.0
)
