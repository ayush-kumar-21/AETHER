//! Speech-to-text: whisper.cpp via whisper-rs, loaded once and kept resident.
//!
//! Loaded once at sidecar startup rather than per utterance — model load is
//! the expensive part, and push-to-talk needs to feel instant once the key is
//! released.

use std::path::Path;

use whisper_rs::{FullParams, SamplingStrategy, WhisperContext, WhisperContextParameters};

#[derive(Debug)]
pub enum SttError {
    Load(String),
    Failed(String),
}

pub struct Transcriber {
    ctx: WhisperContext,
}

impl Transcriber {
    pub fn load(model_path: &Path) -> Result<Self, SttError> {
        let path = model_path
            .to_str()
            .ok_or_else(|| SttError::Load("model path is not valid UTF-8".into()))?;
        let ctx = WhisperContext::new_with_params(path, WhisperContextParameters::default())
            .map_err(|e| SttError::Load(e.to_string()))?;
        Ok(Self { ctx })
    }

    /// `pcm` is mono 16-bit PCM at `sample_rate` Hz. whisper.cpp wants 16kHz
    /// mono f32 in [-1.0, 1.0]; the conversion happens here so every caller
    /// hands over exactly what capture.rs already produces.
    pub fn transcribe(&self, pcm: &[i16], sample_rate: u32) -> Result<String, SttError> {
        if sample_rate != 16_000 {
            return Err(SttError::Failed(format!(
                "expected 16kHz audio, got {sample_rate}Hz — resample before calling transcribe"
            )));
        }
        let samples: Vec<f32> = pcm.iter().map(|s| *s as f32 / i16::MAX as f32).collect();

        let mut state = self
            .ctx
            .create_state()
            .map_err(|e| SttError::Failed(e.to_string()))?;
        let mut params = FullParams::new(SamplingStrategy::Greedy { best_of: 1 });
        params.set_print_special(false);
        params.set_print_progress(false);
        params.set_print_realtime(false);
        params.set_print_timestamps(false);

        state
            .full(params, &samples)
            .map_err(|e| SttError::Failed(e.to_string()))?;

        let segments = state
            .full_n_segments()
            .map_err(|e| SttError::Failed(e.to_string()))?;
        let mut text = String::new();
        for i in 0..segments {
            text.push_str(
                &state
                    .full_get_segment_text(i)
                    .map_err(|e| SttError::Failed(e.to_string()))?,
            );
        }
        Ok(text.trim().to_string())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn transcribes_a_real_short_utterance() {
        let model = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("../../.voice-models-test/ggml-base.en.bin"); // populated once, see Step 2 note
        if !model.exists() {
            eprintln!("skipping: no whisper model at {model:?} — see stt.rs test setup note");
            return;
        }
        let transcriber = Transcriber::load(&model).expect("load");

        let wav = hound::WavReader::open("testdata/hello.wav").expect("open fixture");
        let pcm: Vec<i16> = wav.into_samples::<i16>().map(|s| s.unwrap()).collect();

        let text = transcriber.transcribe(&pcm, 16000).expect("transcribe");
        assert!(
            !text.trim().is_empty(),
            "transcription must not be empty for real speech"
        );
    }
}
