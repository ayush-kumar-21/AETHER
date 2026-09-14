//! Mic capture: cpal's default input device, resampled to mono 16kHz i16 —
//! exactly what stt.rs's Transcriber wants, so nothing downstream needs to
//! know or care what the hardware's native rate was.

use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use cpal::traits::{DeviceTrait, HostTrait, StreamTrait};

const TARGET_RATE: u32 = 16_000;

#[derive(Debug)]
pub enum CaptureError {
    NoInputDevice,
    Failed(String),
}

/// Records until `stop` fires or `max_duration` elapses, whichever comes
/// first. Blocking — call it via `spawn_blocking`, matching how the hotkey
/// waits it runs alongside are also blocking OS calls.
///
/// Always returns 16kHz mono: this asks the device for a native 16kHz config
/// first (via `SupportedStreamConfigRange`), and only falls back to a linear
/// resample if the device can't do 16kHz directly. `stt::Transcriber::transcribe`
/// hard-errors on anything else, so this can't be skipped.
pub fn record_until(
    mut stop: tokio::sync::oneshot::Receiver<()>,
    max_duration: Duration,
) -> Result<(Vec<i16>, u32), CaptureError> {
    let host = cpal::default_host();
    let device = host
        .default_input_device()
        .ok_or(CaptureError::NoInputDevice)?;

    let config = pick_config(&device)?;
    let sample_rate = config.sample_rate().0;
    let channels = config.channels() as usize;

    let samples = Arc::new(Mutex::new(Vec::<i16>::new()));
    let samples_cb = samples.clone();

    let stream = device
        .build_input_stream(
            &config.into(),
            move |data: &[f32], _| {
                let mut buf = samples_cb.lock().unwrap();
                // Downmix to mono by taking every `channels`-th frame's first
                // channel — good enough for speech, and matches what
                // stt.rs::transcribe expects (mono only).
                for frame in data.chunks(channels) {
                    let v = (frame[0].clamp(-1.0, 1.0) * i16::MAX as f32) as i16;
                    buf.push(v);
                }
            },
            move |err| eprintln!("aether-sys: capture stream error: {err}"),
            None,
        )
        .map_err(|e| match e {
            cpal::BuildStreamError::DeviceNotAvailable => CaptureError::NoInputDevice,
            other => CaptureError::Failed(other.to_string()),
        })?;

    stream.play().map_err(|e| match e {
        cpal::PlayStreamError::DeviceNotAvailable => CaptureError::NoInputDevice,
        other => CaptureError::Failed(other.to_string()),
    })?;

    let start = Instant::now();
    // Blocking recv with a poll against max_duration: oneshot has no
    // recv_timeout, so this polls at a short interval rather than blocking
    // forever past the cap.
    loop {
        if start.elapsed() >= max_duration {
            break;
        }
        match stop.try_recv() {
            Ok(()) | Err(tokio::sync::oneshot::error::TryRecvError::Closed) => break,
            Err(tokio::sync::oneshot::error::TryRecvError::Empty) => {
                std::thread::sleep(Duration::from_millis(20));
            }
        }
    }
    drop(stream);

    let recorded = Arc::try_unwrap(samples)
        .map_err(|_| CaptureError::Failed("capture callback still holds the buffer".into()))?
        .into_inner()
        .unwrap();

    if sample_rate == TARGET_RATE {
        Ok((recorded, sample_rate))
    } else {
        Ok((
            linear_resample(&recorded, sample_rate, TARGET_RATE),
            TARGET_RATE,
        ))
    }
}

/// Prefer a config that offers 16kHz natively; fall back to the device's
/// default config (whatever rate that is) and resample after the fact.
fn pick_config(device: &cpal::Device) -> Result<cpal::SupportedStreamConfig, CaptureError> {
    let ranges = device.supported_input_configs().map_err(config_error)?;

    for range in ranges {
        if range.min_sample_rate().0 <= TARGET_RATE && TARGET_RATE <= range.max_sample_rate().0 {
            return Ok(range.with_sample_rate(cpal::SampleRate(TARGET_RATE)));
        }
    }

    device.default_input_config().map_err(default_config_error)
}

// A headless CI runner is the case this exists for: ALSA's "default"
// pseudo-device still shows up from `default_input_device()`, but querying
// it fails with `DeviceNotAvailable` the moment anything real is asked of
// it. That is functionally no microphone, not a distinct failure, and a
// caller checking for `NoInputDevice` specifically (to show a friendly "no
// microphone found" message) should not have to also know cpal's error
// shape to catch this case.
fn config_error(e: cpal::SupportedStreamConfigsError) -> CaptureError {
    match e {
        cpal::SupportedStreamConfigsError::DeviceNotAvailable => CaptureError::NoInputDevice,
        other => CaptureError::Failed(other.to_string()),
    }
}

fn default_config_error(e: cpal::DefaultStreamConfigError) -> CaptureError {
    match e {
        cpal::DefaultStreamConfigError::DeviceNotAvailable => CaptureError::NoInputDevice,
        other => CaptureError::Failed(other.to_string()),
    }
}

/// Minimal linear-interpolation resampler — good enough for speech going
/// into whisper.cpp, not a general-purpose DSP resampler.
///
/// ponytail: nearest/linear interpolation only, no anti-aliasing filter for
/// downsampling; upgrade to a proper windowed-sinc resampler if transcription
/// quality on non-16kHz-native devices turns out to matter.
fn linear_resample(samples: &[i16], from_rate: u32, to_rate: u32) -> Vec<i16> {
    if samples.is_empty() || from_rate == to_rate {
        return samples.to_vec();
    }
    let ratio = from_rate as f64 / to_rate as f64;
    let out_len = ((samples.len() as f64) / ratio).round() as usize;
    let mut out = Vec::with_capacity(out_len);
    for i in 0..out_len {
        let src_pos = i as f64 * ratio;
        let idx = src_pos.floor() as usize;
        let frac = src_pos - idx as f64;
        let s0 = samples[idx.min(samples.len() - 1)] as f64;
        let s1 = samples[(idx + 1).min(samples.len() - 1)] as f64;
        out.push((s0 + (s1 - s0) * frac).round() as i16);
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use tokio::sync::{oneshot, Mutex};

    // The two tests below both open the default input device. Run in
    // parallel (cargo test's default), opening two streams on the same real
    // device at once causes CoreAudio/ALSA contention that blows past their
    // tight timing budgets — this is a test-isolation fix, not a change to
    // record_until's behavior. ponytail: process-wide test mutex, fine for
    // two tests in one file.
    static DEVICE_LOCK: Mutex<()> = Mutex::const_new(());

    // GitHub's windows-latest runners have no real audio device, and unlike
    // ALSA on headless Linux, WASAPI does not fail that gracefully: opening
    // a stream against it does not return an error `record_until` can catch
    // — it raises a raw STATUS_ACCESS_VIOLATION from inside cpal's WASAPI
    // backend, an OS-level exception no Result or catch_unwind reaches.
    // Confirmed by running the suite serialized (--test-threads=1) with
    // RUST_BACKTRACE=full: the first of these two tests to run passes; the
    // second, reopening the same nonexistent device, crashes the whole test
    // binary with no Rust-catchable error and no backtrace frames at all —
    // exactly what a raw SEH crash from native code looks like, as opposed
    // to a Rust panic. `CI` is set by GitHub Actions (and by most other CI
    // systems) precisely so code can tell a real machine from a runner; a
    // developer running these locally on Windows, with a real microphone,
    // still gets full coverage.
    fn skip_on_headless_windows_ci() -> bool {
        cfg!(windows) && std::env::var_os("CI").is_some()
    }

    #[tokio::test]
    async fn stops_at_max_duration_when_never_cancelled() {
        if skip_on_headless_windows_ci() {
            eprintln!("skipping: cpal/WASAPI crashes rather than erroring on this runner");
            return;
        }
        let _guard = DEVICE_LOCK.lock().await;
        let (_tx, rx) = oneshot::channel::<()>();
        let start = std::time::Instant::now();
        let result =
            tokio::task::spawn_blocking(move || record_until(rx, Duration::from_millis(300)))
                .await
                .unwrap();
        // On a CI runner with no input device, NoInputDevice is an acceptable
        // outcome — the timing property is what this test actually guards.
        match result {
            Ok((_, sample_rate)) => assert_eq!(sample_rate, 16_000),
            Err(CaptureError::NoInputDevice) => {}
            Err(e) => panic!("unexpected error: {e:?}"),
        }
        assert!(
            start.elapsed() < Duration::from_secs(2),
            "must not run past max_duration"
        );
    }

    #[tokio::test]
    async fn stops_immediately_when_cancelled() {
        if skip_on_headless_windows_ci() {
            eprintln!("skipping: cpal/WASAPI crashes rather than erroring on this runner");
            return;
        }
        let _guard = DEVICE_LOCK.lock().await;
        let (tx, rx) = oneshot::channel::<()>();
        tx.send(()).unwrap();
        let start = std::time::Instant::now();
        let result = tokio::task::spawn_blocking(move || record_until(rx, Duration::from_secs(10)))
            .await
            .unwrap();
        if !matches!(result, Err(CaptureError::NoInputDevice)) {
            result.expect("recording with an immediate cancel should succeed quickly");
        }
        assert!(
            start.elapsed() < Duration::from_secs(1),
            "an immediate cancel must not wait"
        );
    }
}
