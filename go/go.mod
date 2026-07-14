module github.com/ZC-eto/cpa-plugin-xai-smart-router/go

go 1.26.0

require (
	github.com/router-for-me/CLIProxyAPI/v7 v7.0.0
	gopkg.in/yaml.v3 v3.0.1
)

// Local monorepo build (when developing next to a CLIProxyAPI checkout):
replace github.com/router-for-me/CLIProxyAPI/v7 => ../../../..
