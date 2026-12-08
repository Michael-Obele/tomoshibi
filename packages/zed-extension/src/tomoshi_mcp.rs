use schemars::JsonSchema;
use serde::Deserialize;

use zed::settings::ContextServerSettings;
use zed_extension_api::{
    self as zed, serde_json, Command, ContextServerConfiguration, ContextServerId, Os, Project,
    Result,
};

const TOMOSHI_PACKAGE: &str = "tomoshi";
const TOMOSHI_VERSION: &str = "latest";
const DEFAULT_API_URL: &str = "http://localhost:7431";

struct TomoshiExtension;

#[derive(Debug, Default, Deserialize, JsonSchema)]
struct TomoshiContextServerSettings {
    /// Base URL of the Tomoshibi API. Default: http://localhost:7431
    #[serde(default)]
    api_url: Option<String>,
    /// API key, when the Tomoshibi server sets API_KEYS.
    #[serde(default)]
    api_key: Option<String>,
    /// Comma list of env var names to forward to the backend, or "false" to disable.
    #[serde(default)]
    forward_env: Option<String>,
}

impl zed::Extension for TomoshiExtension {
    fn new() -> Self {
        Self
    }

    fn context_server_command(
        &mut self,
        _context_server_id: &ContextServerId,
        project: &Project,
    ) -> Result<Command> {
        let version = zed::npm_package_installed_version(TOMOSHI_PACKAGE)?;
        if version.is_none() {
            zed::npm_install_package(TOMOSHI_PACKAGE, TOMOSHI_VERSION)?;
        }

        let settings = ContextServerSettings::for_project("mcp-server-tomoshi", project)?;
        let settings: TomoshiContextServerSettings = settings
            .settings
            .map(|v| serde_json::from_value(v).map_err(|e| e.to_string()))
            .transpose()?
            .unwrap_or_default();

        let mut env = vec![(
            "TOMOSHI_API_URL".to_string(),
            settings
                .api_url
                .unwrap_or_else(|| DEFAULT_API_URL.to_string()),
        )];
        if let Some(key) = settings.api_key {
            env.push(("TOMOSHI_API_KEY".to_string(), key));
        }
        if let Some(forward) = settings.forward_env {
            env.push(("TOMOSHI_FORWARD_ENV".to_string(), forward));
        }

        let command = if matches!(zed::current_platform().0, Os::Windows) {
            "node_modules/.bin/tomoshi.cmd".to_string()
        } else {
            let path = "node_modules/.bin/tomoshi";
            zed::make_file_executable(path)?;
            path.to_string()
        };

        Ok(Command {
            command,
            args: Vec::new(),
            env,
        })
    }

    fn context_server_configuration(
        &mut self,
        _context_server_id: &ContextServerId,
        _project: &Project,
    ) -> Result<Option<ContextServerConfiguration>> {
        let installation_instructions =
            include_str!("../configuration/installation_instructions.md").to_string();
        let default_settings = include_str!("../configuration/default_settings.jsonc").to_string();
        let settings_schema = serde_json::to_string(&schemars::schema_for!(
            TomoshiContextServerSettings
        ))
        .map_err(|e| e.to_string())?;

        Ok(Some(ContextServerConfiguration {
            installation_instructions,
            default_settings,
            settings_schema,
        }))
    }
}

zed::register_extension!(TomoshiExtension);
