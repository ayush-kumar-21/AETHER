//! gRPC glue over `models::ensure`, `capture`, `hotkey`, `stt` and `tts`.

use std::path::PathBuf;
use std::pin::Pin;
use std::sync::OnceLock;
use std::time::Duration;

use tokio_stream::Stream;
use tonic::{Request, Response, Status};

use crate::capture;
use crate::hotkey;
use crate::models::{self, ModelError, PIPER_CONFIG, PIPER_MODEL, WHISPER_MODEL};
use crate::proto::voice_server::Voice;
use crate::proto::{AwaitRequest, Empty, ModelProgress, SpeakRequest, SpeechAudio, UtteranceText};
use crate::stt::Transcriber;
use crate::tts::Synthesizer;

pub struct VoiceService {
    models_dir: PathBuf,
    // Both lazily loaded on first use rather than at construction: the sidecar
    // must still start (Health/Apps/EnsureVoiceModels all need to work) even
    // before the models have been downloaded.
    transcriber: OnceLock<Transcriber>,
    synthesizer: OnceLock<Synthesizer>,
}

impl VoiceService {
    pub fn new(models_dir: PathBuf) -> Self {
        Self {
            models_dir,
            transcriber: OnceLock::new(),
            synthesizer: OnceLock::new(),
        }
    }

    #[allow(clippy::result_large_err)] // Status is the RPC error type everywhere else too
    fn transcriber(&self) -> Result<&Transcriber, Status> {
        if let Some(t) = self.transcriber.get() {
            return Ok(t);
        }
        let path = models::model_path(&self.models_dir, &WHISPER_MODEL);
        let loaded = Transcriber::load(&path).map_err(|e| {
            Status::failed_precondition(format!(
                "voice model not ready ({e:?}); call EnsureVoiceModels first"
            ))
        })?;
        Ok(self.transcriber.get_or_init(|| loaded))
    }

    #[allow(clippy::result_large_err)] // as above
    fn synthesizer(&self) -> Result<&Synthesizer, Status> {
        if let Some(s) = self.synthesizer.get() {
            return Ok(s);
        }
        let model = models::model_path(&self.models_dir, &PIPER_MODEL);
        let config = models::model_path(&self.models_dir, &PIPER_CONFIG);
        let loaded = Synthesizer::load(&model, &config).map_err(|e| {
            Status::failed_precondition(format!(
                "voice model not ready ({e:?}); call EnsureVoiceModels first"
            ))
        })?;
        Ok(self.synthesizer.get_or_init(|| loaded))
    }
}

impl From<ModelError> for Status {
    fn from(err: ModelError) -> Status {
        match err {
            ModelError::Network(m) => Status::internal(m),
            ModelError::Io(m) => Status::internal(m),
            ModelError::ChecksumMismatch(m) => Status::data_loss(m),
        }
    }
}

#[tonic::async_trait]
impl Voice for VoiceService {
    async fn await_utterance(
        &self,
        req: Request<AwaitRequest>,
    ) -> Result<Response<UtteranceText>, Status> {
        let req = req.into_inner();
        let chord = hotkey::parse_chord(&req.chord)
            .map_err(|e| Status::invalid_argument(format!("{e:?}")))?;
        let max = Duration::from_millis(req.max_duration_ms as u64);

        tokio::task::spawn_blocking({
            let chord = chord.clone();
            move || hotkey::wait_for_press(&chord)
        })
        .await
        .map_err(|e| Status::internal(e.to_string()))?
        .map_err(|e| Status::failed_precondition(format!("{e:?}")))?;

        let (cancel_tx, cancel_rx) = tokio::sync::oneshot::channel();
        let capture_handle =
            tokio::task::spawn_blocking(move || capture::record_until(cancel_rx, max));

        tokio::task::spawn_blocking({
            let chord = chord.clone();
            move || hotkey::wait_for_release(&chord, max)
        })
        .await
        .map_err(|e| Status::internal(e.to_string()))?
        .map_err(|e| Status::failed_precondition(format!("{e:?}")))?;

        let _ = cancel_tx.send(());
        let (pcm, sample_rate) = capture_handle
            .await
            .map_err(|e| Status::internal(e.to_string()))?
            .map_err(|e| Status::internal(format!("{e:?}")))?;

        let text = self
            .transcriber()?
            .transcribe(&pcm, sample_rate)
            .map_err(|e| Status::internal(format!("{e:?}")))?;

        Ok(Response::new(UtteranceText { text }))
    }

    async fn speak(&self, req: Request<SpeakRequest>) -> Result<Response<SpeechAudio>, Status> {
        let audio = self
            .synthesizer()?
            .synthesize(&req.into_inner().text)
            .map_err(|e| Status::internal(format!("{e:?}")))?;

        Ok(Response::new(SpeechAudio {
            audio,
            format: "wav".into(),
        }))
    }

    type EnsureVoiceModelsStream =
        Pin<Box<dyn Stream<Item = Result<ModelProgress, Status>> + Send + 'static>>;

    async fn ensure_voice_models(
        &self,
        _: Request<Empty>,
    ) -> Result<Response<Self::EnsureVoiceModelsStream>, Status> {
        let dir = self.models_dir.clone();
        let (tx, rx) = tokio::sync::mpsc::channel(8);

        tokio::spawn(async move {
            // ponytail: try_send can drop a progress tick if the client reads
            // slower than chunks arrive; fine for a progress bar, upgrade to
            // an unbounded channel if a client ever needs every tick.
            let result = models::ensure(&dir, |model, bytes_done, bytes_total| {
                let _ = tx.try_send(Ok(ModelProgress {
                    model: model.to_string(),
                    bytes_done: bytes_done as i64,
                    bytes_total: bytes_total as i64,
                    done: false,
                    error: String::new(),
                }));
            })
            .await;

            let final_progress = match result {
                Ok(()) => ModelProgress {
                    model: String::new(),
                    bytes_done: 0,
                    bytes_total: 0,
                    done: true,
                    error: String::new(),
                },
                Err(err) => ModelProgress {
                    model: String::new(),
                    bytes_done: 0,
                    bytes_total: 0,
                    done: true,
                    error: format!("{err:?}"),
                },
            };
            let _ = tx.send(Ok(final_progress)).await;
        });

        let stream = tokio_stream::wrappers::ReceiverStream::new(rx);
        Ok(Response::new(Box::pin(stream)))
    }
}
