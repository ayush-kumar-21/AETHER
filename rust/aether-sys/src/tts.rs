//! Text-to-speech: a Piper voice run through ONNX Runtime, loaded once and kept
//! resident for the same reason stt.rs's Transcriber is.
//!
//! Piper's inputs are phoneme ids, not text, so a real implementation needs
//! espeak-ng grapheme-to-phoneme plus Piper's exact id packing (BOS, then every
//! phoneme id followed by a pad id, then EOS) and its exact ONNX input tensors
//! (`input` [1,N] i64, `input_lengths` [1] i64, `scales` [3] f32 =
//! [noise_scale, length_scale, noise_w], plus `sid` only when multi-speaker).
//! Rather than hand-port that format, this delegates to `piper-rs`, which
//! vendors espeak-ng and implements exactly that packing — verified by reading
//! its source against rhasspy/piper's own `voice.py`, and then by speaking a
//! known sentence and transcribing it back (see the round-trip test below).
//! Note the tensors are bound positionally, not by name: `ort::inputs![…]` in
//! the order the graph declares them.

use std::path::Path;
use std::sync::Mutex;

use piper_rs::Piper;

#[derive(Debug)]
pub enum TtsError {
    Load(String),
    Failed(String),
}

/// espeak-ng keeps global mutable state and is **not thread-safe**: it parses
/// into shared clause buffers, and `espeak_SetVoiceByName` sets a global
/// voice. `piper-rs` calls into it without any lock, so two concurrent
/// `synthesize` calls — even on different `Synthesizer`s — corrupt each
/// other's phonemes and produce audio with words dropped or swapped in from
/// the other call. No error, just wrong speech.
///
/// Caught by the round-trip test below, which failed about one run in four
/// with words missing and a word from a concurrent test's text spliced in.
/// The lock has to be process-wide rather than per-`Synthesizer`, because the
/// state being protected belongs to the C library, not to any one instance.
static ESPEAK: Mutex<()> = Mutex::new(());

pub struct Synthesizer {
    // Separate from ESPEAK and serving a different purpose: piper-rs takes
    // &mut self (ort's Session::run does), so this provides the interior
    // mutability that keeps the public interface `&self`, matching Transcriber
    // and letting the service hold one in a OnceLock.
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
    /// ponytail: serialised process-wide by ESPEAK, so concurrent Speak calls
    /// queue rather than run in parallel. Correctness first — espeak-ng cannot
    /// be called concurrently at all. Lifting this needs a phonemizer that is
    /// actually thread-safe, not a finer-grained lock.
    pub fn synthesize(&self, text: &str) -> Result<Vec<u8>, TtsError> {
        // Always ESPEAK before `piper`, and nothing takes them in any other
        // order, so the pair cannot deadlock.
        //
        // ESPEAK guards `()`, not real state, so a prior panic under it
        // leaves nothing to actually be corrupted — recovering via
        // into_inner() is correct and means one panicked call does not
        // permanently break every synthesis attempt after it. `piper`'s lock
        // below guards a real Piper session, where a panic mid-use could
        // genuinely leave state inconsistent, so that one still fails loudly.
        let _espeak = ESPEAK
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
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
        // Through ESPEAK for the same reason synthesize goes through it: this
        // calls the same non-thread-safe library, and without the lock it
        // corrupts whatever synthesis is running beside it.
        let _espeak = ESPEAK.lock().unwrap();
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
        let Some(base) = crate::testing::voice_models(&[
            "en_US-lessac-medium.onnx",
            "en_US-lessac-medium.onnx.json",
        ]) else {
            return;
        };

        let synth = Synthesizer::load(
            &base.join("en_US-lessac-medium.onnx"),
            &base.join("en_US-lessac-medium.onnx.json"),
        )
        .expect("load");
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
    /// so it skips like the others unless `VOICE_MODELS=1` forces it to run.
    #[test]
    fn synthesized_speech_transcribes_back_to_the_input_text() {
        let Some(base) = crate::testing::voice_models(&[
            "en_US-lessac-medium.onnx",
            "en_US-lessac-medium.onnx.json",
            "ggml-base.en.bin",
        ]) else {
            return;
        };

        const SENTENCE: &str = "the quick brown fox jumps over the lazy dog";
        let wav = Synthesizer::load(
            &base.join("en_US-lessac-medium.onnx"),
            &base.join("en_US-lessac-medium.onnx.json"),
        )
        .expect("load")
        .synthesize(SENTENCE)
        .expect("synthesize");

        let reader = hound::WavReader::new(std::io::Cursor::new(&wav)).expect("valid WAV");
        let rate = reader.spec().sample_rate;
        let pcm: Vec<i16> = reader.into_samples::<i16>().map(|s| s.unwrap()).collect();
        let heard = crate::stt::Transcriber::load(&base.join("ggml-base.en.bin"))
            .expect("whisper load")
            .transcribe(&downsample_to_16k(&pcm, rate), 16_000)
            .expect("transcribe");

        assert_says(
            &words(&heard),
            SENTENCE,
            "spoken audio did not transcribe back to what was asked for — \
             phoneme ids or the input tensors are wrong",
        );
    }

    /// Exact transcripts are not a stable oracle: Piper is stochastic
    /// (`noise_scale` 0.667) so the same text synthesizes differently every
    /// call, and whisper then slips on unstressed function words — "the"
    /// comes back as "a", a trailing "-ed" vanishes. Roughly one run in six.
    ///
    /// Requiring every *distinctive* word instead keeps all the diagnostic
    /// power that matters: a wrong phoneme map or a mis-built tensor does not
    /// produce a sentence with one article off, it produces something with no
    /// relation to the text at all.
    fn assert_says(heard: &[String], expected: &str, context: &str) {
        for want in expected.split(' ').filter(|w| w.len() > 3) {
            assert!(
                heard.iter().any(|h| h.starts_with(&want[..4])),
                "{context}\nmissing {want:?} from the transcription\n\
                 wanted: {expected:?}\nheard:  {heard:?}"
            );
        }
    }

    /// Regression test for the espeak-ng data race that the round-trip test
    /// above caught by accident, roughly one run in four: concurrent calls
    /// corrupted each other's phonemes, dropping words and splicing in words
    /// from the other caller's text. Without the ESPEAK lock this fails
    /// reliably; with it, every sentence comes back intact.
    #[test]
    fn concurrent_synthesis_does_not_corrupt_each_other() {
        let Some(base) = crate::testing::voice_models(&[
            "en_US-lessac-medium.onnx",
            "en_US-lessac-medium.onnx.json",
            "ggml-base.en.bin",
        ]) else {
            return;
        };

        // Deliberately plain, everyday vocabulary sharing no content words.
        // Pangrams and number words are bad oracles here: whisper renders
        // "five" as "5" and mishears rare words like "piqued", which looks
        // like corruption but reproduces identically in sequential runs.
        const SENTENCES: [&str; 4] = [
            "she sells seashells by the seashore today",
            "the elephant walked slowly through the tall green grass",
            "my brother plays guitar in a band every weekend",
            "we opened the window to let the fresh air inside",
        ];

        // One Synthesizer PER THREAD, deliberately. Sharing a single one would
        // prove nothing: its own `piper` mutex would serialise the threads and
        // the test would pass with or without ESPEAK. Separate instances are
        // what the original accidental failure looked like — two tests each
        // holding their own Synthesizer — and only ESPEAK serialises those.
        let spoken: Vec<(usize, Vec<u8>)> = std::thread::scope(|scope| {
            let handles: Vec<_> = SENTENCES
                .iter()
                .enumerate()
                .map(|(i, text)| {
                    let base = &base;
                    scope.spawn(move || {
                        let synth = Synthesizer::load(
                            &base.join("en_US-lessac-medium.onnx"),
                            &base.join("en_US-lessac-medium.onnx.json"),
                        )
                        .expect("load");
                        // Several passes per thread: one synthesis each is a
                        // narrow window and the race only caught it about a
                        // third of the time. Repeating widens the overlap so
                        // a reintroduced bug fails reliably rather than
                        // flakily-in-reverse.
                        let mut wav = Vec::new();
                        for _ in 0..4 {
                            wav = synth.synthesize(text).expect("synthesize");
                        }
                        (i, wav)
                    })
                })
                .collect();
            handles.into_iter().map(|h| h.join().unwrap()).collect()
        });

        let whisper =
            crate::stt::Transcriber::load(&base.join("ggml-base.en.bin")).expect("whisper load");
        for (i, wav) in spoken {
            let reader = hound::WavReader::new(std::io::Cursor::new(&wav)).expect("valid WAV");
            let rate = reader.spec().sample_rate;
            let pcm: Vec<i16> = reader.into_samples::<i16>().map(|s| s.unwrap()).collect();
            let heard = whisper
                .transcribe(&downsample_to_16k(&pcm, rate), 16_000)
                .expect("transcribe");
            // Nothing of this sentence may be missing...
            let spoken = words(&heard);
            assert_says(
                &spoken,
                SENTENCES[i],
                &format!("sentence {i} lost words — espeak-ng state leaked between threads"),
            );

            // ...and nothing from a *different* thread's sentence may appear.
            // This half is what the race actually produced, and no amount of
            // ordinary mishearing invents a word from another sentence.
            let own: Vec<&str> = SENTENCES[i].split(' ').collect();
            for foreign in SENTENCES
                .iter()
                .enumerate()
                .filter(|(j, _)| *j != i)
                .flat_map(|(_, s)| s.split(' '))
                .filter(|w| w.len() > 3 && !own.contains(w))
            {
                assert!(
                    !spoken.iter().any(|h| h == foreign),
                    "sentence {i} picked up {foreign:?} from another thread's text — \
                     espeak-ng state leaked between threads.\nheard: {spoken:?}"
                );
            }
        }
    }

    fn words(s: &str) -> Vec<String> {
        s.to_lowercase()
            .split(|c: char| !c.is_ascii_alphabetic())
            .filter(|w| !w.is_empty())
            .map(str::to_string)
            .collect()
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
