pub mod apps;
pub mod apps_service;
pub mod capture;
pub mod fold;
pub mod health;
pub mod hotkey;
pub mod input;
pub mod input_service;
pub mod models;
pub mod runtime;
pub mod stt;
pub mod tts;
pub mod voice_service;

pub mod proto {
    tonic::include_proto!("aether.sys.v1");
}

#[cfg(test)]
pub(crate) mod testing {
    use std::path::{Path, PathBuf};

    /// Guards the tests that need a real voice model on disk. The models are
    /// hundreds of megabytes and fetched by hand into `.voice-models-test/`
    /// (gitignored), so by default an absent one skips the test.
    ///
    /// That default means these tests always skip in CI, which would let a
    /// phoneme-mapping or tensor regression ship green. **Set `VOICE_MODELS=1`
    /// and a missing model becomes a hard failure instead** — so at least one
    /// machine, or a future dedicated CI job, actually enforces them.
    pub fn voice_models(files: &[&str]) -> Option<PathBuf> {
        let base = Path::new(env!("CARGO_MANIFEST_DIR")).join("../../.voice-models-test");
        let missing: Vec<&str> = files
            .iter()
            .copied()
            .filter(|f| !base.join(f).exists())
            .collect();

        if missing.is_empty() {
            return Some(base);
        }
        assert!(
            std::env::var_os("VOICE_MODELS").is_none(),
            "VOICE_MODELS is set, so voice tests must run, but {} is missing from {}",
            missing.join(", "),
            base.display()
        );
        eprintln!(
            "skipping: {} missing from {} — set VOICE_MODELS=1 to make this a failure",
            missing.join(", "),
            base.display()
        );
        None
    }
}
