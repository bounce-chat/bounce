//! The configuration blob handed across the FFI boundary.
//!
//! The Go side turns its `Config` struct into this JSON blob; everything here
//! is already normalised.

use std::path::PathBuf;

use arti_client::config::{TorClientConfig, TorClientConfigBuilder};
use serde::Deserialize;

/// Everything the Rust side needs in order to stand up a client.
#[derive(Debug, Clone, Default, Deserialize)]
#[serde(default)]
pub struct Config {
    /// Directory where Arti keeps its state and directory cache. Required.
    pub data_directory: String,
    /// Start without connecting to the Tor network.
    pub disable_network: bool,
    /// Whether to use the configured bridges.
    pub use_bridges: bool,
    /// Torrc-style bridge lines.
    #[serde(deserialize_with = "null_as_default")]
    pub bridges: Vec<String>,
}

/// Deserialize `null` as the type's default rather than failing.
///
/// `#[serde(default)]` only covers a *missing* field, but Go marshals a nil
/// slice as an explicit `null`, which would otherwise be a hard error.
fn null_as_default<'de, D, T>(d: D) -> Result<T, D::Error>
where
    D: serde::Deserializer<'de>,
    T: Default + Deserialize<'de>,
{
    Ok(Option::<T>::deserialize(d)?.unwrap_or_default())
}

impl Config {
    /// Parse the JSON blob handed over from Go.
    pub fn from_json(raw: &str) -> Result<Self, String> {
        let cfg: Config = serde_json::from_str(raw).map_err(|e| format!("invalid config: {e}"))?;
        if cfg.data_directory.is_empty() {
            return Err("config: data_directory is required".to_string());
        }
        Ok(cfg)
    }

    /// Arti keeps state and cache separately; both live under the single
    /// `data_directory` that Go hands us, so the layout stays self-contained.
    pub fn state_dir(&self) -> PathBuf {
        PathBuf::from(&self.data_directory).join("arti-state")
    }

    /// See [`Config::state_dir`].
    pub fn cache_dir(&self) -> PathBuf {
        PathBuf::from(&self.data_directory).join("arti-cache")
    }

    /// Build the Arti client configuration this config describes.
    pub fn to_tor_client_config(&self) -> Result<TorClientConfig, String> {
        let mut builder =
            TorClientConfigBuilder::from_directories(self.state_dir(), self.cache_dir());

        // Only police the directories we create ourselves. Arti otherwise
        // walks the whole ancestor chain and refuses to start if any of it is
        // group- or world-writable, which fails for a data directory under
        // /tmp or a shared home.
        builder
            .storage()
            .permissions()
            .ignore_prefix(PathBuf::from(&self.data_directory));

        // Onion services are ephemeral: the caller holds the identity key and
        // the client forgets it on shutdown. An in-memory keystore keeps onion
        // keys off disk.
        builder
            .storage()
            .keystore()
            .primary()
            .kind(tor_keymgr::config::ArtiKeystoreKind::Ephemeral.into());

        if self.use_bridges && !self.bridges.is_empty() {
            let bridges: Vec<_> = self
                .bridges
                .iter()
                .map(|b| {
                    b.parse::<arti_client::config::BridgeConfigBuilder>()
                        .map_err(|e| format!("invalid bridge {b:?}: {e}"))
                })
                .collect::<Result<_, _>>()?;
            *builder.bridges().bridges() = bridges;
            builder
                .bridges()
                .enabled(tor_config::BoolOrAuto::Explicit(true));
        }

        builder.build().map_err(|e| format!("invalid config: {e}"))
    }
}

#[cfg(test)]
mod test {
    use super::*;

    #[test]
    fn data_directory_is_required() {
        assert!(Config::from_json("{}").is_err());
    }

    /// Go marshals a nil slice as `null`, so the config must survive it.
    #[test]
    fn null_bridges_are_accepted() {
        let cfg =
            Config::from_json(r#"{"data_directory":"/tmp/x","bridges":null}"#).expect("parse");
        assert!(cfg.bridges.is_empty());

        let cfg = Config::from_json(r#"{"data_directory":"/tmp/x","bridges":[]}"#).expect("parse");
        assert!(cfg.bridges.is_empty());

        let cfg = Config::from_json(r#"{"data_directory":"/tmp/x"}"#).expect("parse");
        assert!(cfg.bridges.is_empty());
    }

    #[test]
    fn dirs_live_under_the_data_directory() {
        let cfg = Config::from_json(r#"{"data_directory":"/tmp/dd"}"#).unwrap();
        assert_eq!(cfg.state_dir(), PathBuf::from("/tmp/dd/arti-state"));
        assert_eq!(cfg.cache_dir(), PathBuf::from("/tmp/dd/arti-cache"));
    }
}
