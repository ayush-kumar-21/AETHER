//! Text-to-speech: a Piper voice run through ONNX Runtime, loaded once and kept
//! resident for the same reason stt.rs's Transcriber is.
//!
//! Piper's inputs are phoneme ids, not text, so a real implementation needs
//! espeak-ng grapheme-to-phoneme plus Piper's exact id packing (BOS, then every
//! phoneme id followed by a pad id, then EOS) and its exact ONNX input tensors
//! (`input` [1,N] i64, `input_lengths` [1] i64, `scales` [3] f32 =
//! [noise_scale, length_scale, noise_w], plus `sid` only when multi-speaker).
//! Rather than hand-port that format — which nothing here can test against a
//! real voice — this delegates to `piper-rs`, which vendors espeak-ng and
//! implements exactly that packing. See the task-6 report for the line-by-line
//! comparison against rhasspy/piper's own `voice.py`.

use std::path::Path;
use std::sync::Mutex;

use piper_rs::Piper;

#[derive(Debug)]
pub enum TtsError {
    Load(String),
    Failed(String),
}

pub struct Synthesizer {
    // piper-rs takes &mut self because ort's Session::run does. A Mutex keeps
    // the public interface `&self`, matching Transcriber and letting the
    // service hold one in a OnceLock.
    // ponytail: one lock serialises all synthesis; fine for a single user
    // speaking one reply at a time, revisit if Speak ever fans out.
    piper: Mutex<Piper>,
}

impl Synthesizer {
    pub fn load(model_path: &Path, config_path: &Path) -> Result<Self, TtsError> {
        let piper =
            Piper::new(model_path, config_path).map_err(|e| TtsError::Load(e.to_string()))?;
        Ok(Self {
            piper: Mutex::new(piper),
        })
    }

    /// Returns a complete WAV file's bytes (16-bit mono at the voice's own
    /// sample rate).
    pub fn synthesize(&self, text: &str) -> Result<Vec<u8>, TtsError> {
        let mut piper = self
            .piper
            .lock()
            .map_err(|_| TtsError::Failed("synthesizer lock poisoned".into()))?;
        // Scales and speaker id all default to the voice config's own values.
        let (pcm, sample_rate) = piper
            .create(text, false, None, None, None, None)
            .map_err(|e| TtsError::Failed(e.to_string()))?;
        Ok(encode_wav(&pcm, sample_rate))
    }
}

fn encode_wav(pcm: &[f32], sample_rate: u32) -> Vec<u8> {
    let mut buf = Vec::new();
    {
        let spec = hound::WavSpec {
            channels: 1,
            sample_rate,
            bits_per_sample: 16,
            sample_format: hound::SampleFormat::Int,
        };
        let mut writer = hound::WavWriter::new(std::io::Cursor::new(&mut buf), spec)
            .expect("writing a WAV header into an in-memory buffer cannot fail");
        for s in pcm {
            writer
                .write_sample((s.clamp(-1.0, 1.0) * i16::MAX as f32) as i16)
                .expect("writing a sample into an in-memory buffer cannot fail");
        }
        writer
            .finalize()
            .expect("finalising an in-memory WAV cannot fail");
    }
    buf
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The only part of the Piper path that can be exercised without a real
    /// voice on disk — and the part most likely to break in a shipped build,
    /// since espeak-ng needs its `espeak-ng-data` directory at runtime. If this
    /// fails, `synthesize` would fail too, for the same reason.
    #[test]
    fn espeak_phonemizes_english_to_ipa() {
        let phonemes = espeak_rs::text_to_phonemes("testing one two three", "en-US", None)
            .expect("espeak-ng must initialise and phonemize");
        let joined = phonemes.join("");
        assert!(
            !joined.is_empty(),
            "phonemizer returned nothing for real English text"
        );
        assert!(
            joined.chars().any(|c| !c.is_ascii_alphanumeric()),
            "expected IPA, got something that looks like plain text: {joined:?}"
        );
    }

    #[test]
    fn encodes_pcm_as_a_readable_wav() {
        let wav = encode_wav(&[0.0, 0.5, -0.5, 1.0], 22050);
        let reader = hound::WavReader::new(std::io::Cursor::new(&wav)).expect("valid WAV");
        assert_eq!(reader.spec().sample_rate, 22050);
        assert_eq!(reader.spec().channels, 1);
        assert_eq!(reader.duration(), 4);
    }

    #[test]
    fn synthesizes_nonempty_wav_bytes() {
        let base =
            std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("../../.voice-models-test");
        let model = base.join("en_US-lessac-medium.onnx");
        let config = base.join("en_US-lessac-medium.onnx.json");
        if !model.exists() || !config.exists() {
            eprintln!("skipping: no Piper model at {base:?} — see stt.rs test setup note (Task 4)");
            return;
        }

        let synth = Synthesizer::load(&model, &config).expect("load");
        let wav = synth
            .synthesize("testing one two three")
            .expect("synthesize");

        assert!(!wav.is_empty());
        let reader = hound::WavReader::new(std::io::Cursor::new(&wav)).expect("valid WAV");
        assert!(
            reader.duration() > 0,
            "synthesized audio must have nonzero length"
        );
    }

    /// The one test that can actually catch a wrong phoneme mapping or a
    /// mis-built input tensor: a plumbing test only proves bytes came out, and
    /// garbage phoneme ids produce confident-sounding garbage audio, not an
    /// error. Speaking a known sentence and reading it back through the whisper
    /// model already in this crate closes that gap. Needs both models on disk,
    /// so it skips like the others.
    #[test]
    fn synthesized_speech_transcribes_back_to_the_input_text() {
        let base =
            std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("../../.voice-models-test");
        let model = base.join("en_US-lessac-medium.onnx");
        let config = base.join("en_US-lessac-medium.onnx.json");
        let whisper = base.join("ggml-base.en.bin");
        if !model.exists() || !config.exists() || !whisper.exists() {
            eprintln!("skipping: need both voice models in {base:?}");
            return;
        }

        const SENTENCE: &str = "the quick brown fox jumps over the lazy dog";
        let wav = Synthesizer::load(&model, &config)
            .expect("load")
            .synthesize(SENTENCE)
            .expect("synthesize");

        let reader = hound::WavReader::new(std::io::Cursor::new(&wav)).expect("valid WAV");
        let rate = reader.spec().sample_rate;
        let pcm: Vec<i16> = reader.into_samples::<i16>().map(|s| s.unwrap()).collect();
        let heard = crate::stt::Transcriber::load(&whisper)
            .expect("whisper load")
            .transcribe(&downsample_to_16k(&pcm, rate), 16_000)
            .expect("transcribe");

        let normalised: String = heard
            .to_lowercase()
            .chars()
            .filter(|c| c.is_ascii_lowercase() || *c == ' ')
            .collect();
        assert_eq!(
            normalised.trim(),
            SENTENCE,
            "spoken audio did not transcribe back to what was asked for — \
             phoneme ids or the input tensors are wrong"
        );
    }

    /// Nearest-neighbour decimation, good enough to feed whisper for the test
    /// above and deliberately not part of the shipped path.
    fn downsample_to_16k(pcm: &[i16], from_rate: u32) -> Vec<i16> {
        let ratio = from_rate as f64 / 16_000.0;
        (0..(pcm.len() as f64 / ratio) as usize)
            .map(|i| pcm[(i as f64 * ratio) as usize])
            .collect()
    }
}
