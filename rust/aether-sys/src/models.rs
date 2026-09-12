//! Downloads the two voice model files into a caller-given directory,
//! verifying each against a pinned sha256 before trusting it.
//!
//! This is the only place voice touches the network. Inference itself
//! (stt.rs, tts.rs) never makes a request — the model, once verified, is
//! read from disk and held resident in memory for the life of the process.

use std::path::{Path, PathBuf};

use futures_util::StreamExt;
use sha2::{Digest, Sha256};

#[derive(Debug)]
pub enum ModelError {
    Network(String),
    ChecksumMismatch(String),
    Io(String),
}

#[derive(Debug, Clone)]
pub struct ModelSpec {
    pub name: &'static str,
    pub url: &'static str,
    pub sha256: &'static str,
    pub filename: &'static str,
}

// Real values are filled in once the models are hosted; the shape below is
// what every caller compiles against regardless of where they end up.
// Before this ships: both sha256 placeholders and the exact Piper voice
// choice must be replaced with real pinned values once the models are
// actually fetched once and hashed.
pub const WHISPER_MODEL: ModelSpec = ModelSpec {
    name: "whisper-base.en",
    url: "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-base.en.bin",
    sha256: "137c40403d78fd54d454da0f9bd998f78703390c36d4a5b9707e35eea6c76945", // placeholder — pin the real digest before shipping
    filename: "ggml-base.en.bin",
};

pub const PIPER_MODEL: ModelSpec = ModelSpec {
    name: "piper-voice",
    url: "https://huggingface.co/rhasspy/piper-voices/resolve/main/en/en_US/lessac/medium/en_US-lessac-medium.onnx",
    sha256: "0000000000000000000000000000000000000000000000000000000000000000", // placeholder — pin before shipping
    filename: "en_US-lessac-medium.onnx",
};

pub const PIPER_CONFIG: ModelSpec = ModelSpec {
    name: "piper-voice-config",
    url: "https://huggingface.co/rhasspy/piper-voices/resolve/main/en/en_US/lessac/medium/en_US-lessac-medium.onnx.json",
    sha256: "0000000000000000000000000000000000000000000000000000000000000000", // placeholder — pin before shipping
    filename: "en_US-lessac-medium.onnx.json",
};

pub fn model_path(dir: &Path, spec: &ModelSpec) -> PathBuf {
    dir.join(spec.filename)
}

fn sha256_of(bytes: &[u8]) -> String {
    format!("{:x}", Sha256::digest(bytes))
}

/// Fetch one model into `dir` unless a file already there matches the pinned
/// checksum. `on_progress` fires as bytes arrive; `bytes_total` is 0 when the
/// server did not send a Content-Length.
pub async fn ensure_one(
    spec: &ModelSpec,
    dir: &Path,
    mut on_progress: impl FnMut(&str, u64, u64) + Send,
) -> Result<(), ModelError> {
    let dest = model_path(dir, spec);

    if let Ok(existing) = tokio::fs::read(&dest).await {
        if sha256_of(&existing) == spec.sha256 {
            return Ok(());
        }
    }

    std::fs::create_dir_all(dir).map_err(|e| ModelError::Io(e.to_string()))?;

    let resp = reqwest::get(spec.url)
        .await
        .map_err(|e| ModelError::Network(e.to_string()))?;
    let total = resp.content_length().unwrap_or(0);

    let mut hasher = Sha256::new();
    let mut bytes_done = 0u64;
    let mut body = Vec::new();
    let mut stream = resp.bytes_stream();
    while let Some(chunk) = stream.next().await {
        let chunk = chunk.map_err(|e| ModelError::Network(e.to_string()))?;
        hasher.update(&chunk);
        bytes_done += chunk.len() as u64;
        body.extend_from_slice(&chunk);
        on_progress(spec.name, bytes_done, total);
    }

    let got = format!("{:x}", hasher.finalize());
    if got != spec.sha256 {
        return Err(ModelError::ChecksumMismatch(format!(
            "{}: expected {}, got {}",
            spec.name, spec.sha256, got
        )));
    }

    tokio::fs::write(&dest, &body)
        .await
        .map_err(|e| ModelError::Io(e.to_string()))?;
    Ok(())
}

/// Fetch both voice models plus the Piper config, in order, sharing one
/// progress callback across all three.
pub async fn ensure(
    dir: &Path,
    mut on_progress: impl FnMut(&str, u64, u64) + Send,
) -> Result<(), ModelError> {
    for spec in [&WHISPER_MODEL, &PIPER_MODEL, &PIPER_CONFIG] {
        ensure_one(spec, dir, &mut on_progress).await?;
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::{Arc, Mutex};

    use tempfile::tempdir;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    use tokio::net::TcpListener;

    // `reqwest::get` (this version, with the `stream` feature) refuses
    // `file://` URLs outright ("builder error for url") rather than reading
    // the local file, so the download path is exercised against a real
    // socket instead — a tiny one-shot HTTP server on loopback, per the
    // brief's documented fallback, rather than weakening what the tests
    // assert.
    async fn serve_once(body: &'static [u8]) -> String {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        tokio::spawn(async move {
            if let Ok((mut socket, _)) = listener.accept().await {
                let mut buf = [0u8; 1024];
                let _ = socket.read(&mut buf).await;
                let header = format!(
                    "HTTP/1.1 200 OK\r\nContent-Length: {}\r\nConnection: close\r\n\r\n",
                    body.len()
                );
                let _ = socket.write_all(header.as_bytes()).await;
                let _ = socket.write_all(body).await;
                let _ = socket.shutdown().await;
            }
        });
        format!("http://{addr}")
    }

    async fn spec_for(bytes: &'static [u8]) -> ModelSpec {
        let hash = format!("{:x}", Sha256::digest(bytes));
        ModelSpec {
            name: "test-model",
            url: Box::leak(serve_once(bytes).await.into_boxed_str()),
            sha256: Box::leak(hash.into_boxed_str()),
            filename: "test-model.bin",
        }
    }

    #[tokio::test]
    async fn downloads_a_missing_model_and_reports_progress() {
        let spec = spec_for(b"hello model").await;
        let dest = tempdir().unwrap();
        let seen = Arc::new(Mutex::new(Vec::new()));
        let seen2 = seen.clone();

        ensure_one(&spec, dest.path(), move |name, done, total| {
            seen2.lock().unwrap().push((name.to_string(), done, total));
        })
        .await
        .expect("download should succeed");

        assert!(model_path(dest.path(), &spec).exists());
        assert!(
            !seen.lock().unwrap().is_empty(),
            "progress must be reported at least once"
        );
    }

    #[tokio::test]
    async fn a_file_already_present_with_a_good_checksum_is_not_redownloaded() {
        let spec = spec_for(b"cached content").await;
        let dest = tempdir().unwrap();
        std::fs::write(model_path(dest.path(), &spec), b"cached content").unwrap();

        let calls = Arc::new(Mutex::new(0));
        let calls2 = calls.clone();
        ensure_one(&spec, dest.path(), move |_, _, _| {
            *calls2.lock().unwrap() += 1;
        })
        .await
        .unwrap();

        assert_eq!(
            *calls.lock().unwrap(),
            0,
            "an already-valid file must not be re-fetched"
        );
    }

    #[tokio::test]
    async fn a_stale_file_with_the_wrong_checksum_is_redownloaded_and_replaced() {
        let spec = spec_for(b"correct content").await;
        let dest = tempdir().unwrap();
        std::fs::write(model_path(dest.path(), &spec), b"corrupt garbage").unwrap();

        let seen = Arc::new(Mutex::new(Vec::new()));
        let seen2 = seen.clone();
        ensure_one(&spec, dest.path(), move |name, done, total| {
            seen2.lock().unwrap().push((name.to_string(), done, total));
        })
        .await
        .expect("a stale file must be replaced by a fresh download");

        assert!(
            !seen.lock().unwrap().is_empty(),
            "progress must be reported — proves a real fetch happened, not a silent no-op"
        );
        let on_disk = std::fs::read(model_path(dest.path(), &spec)).unwrap();
        assert_eq!(
            format!("{:x}", Sha256::digest(&on_disk)),
            spec.sha256,
            "the stale file must be overwritten with content matching the pinned checksum"
        );
    }

    #[tokio::test]
    async fn a_checksum_mismatch_is_rejected() {
        let mut spec = spec_for(b"hello model").await;
        spec.sha256 = "0000000000000000000000000000000000000000000000000000000000000000";
        let dest = tempdir().unwrap();

        let result = ensure_one(&spec, dest.path(), |_, _, _| {}).await;
        assert!(matches!(result, Err(ModelError::ChecksumMismatch(_))));
        assert!(
            !model_path(dest.path(), &spec).exists(),
            "a bad download must not be left in place"
        );
    }
}
