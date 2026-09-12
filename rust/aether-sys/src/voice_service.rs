//! gRPC glue over `models::ensure`. `AwaitUtterance` and `Speak` belong to the
//! STT/TTS tasks that follow this one; here they only report as
//! not-yet-implemented so the service can be registered now.

use std::path::PathBuf;
use std::pin::Pin;

use tokio_stream::Stream;
use tonic::{Request, Response, Status};

use crate::models::{self, ModelError};
use crate::proto::voice_server::Voice;
use crate::proto::{AwaitRequest, Empty, ModelProgress, SpeakRequest, SpeechAudio, UtteranceText};

pub struct VoiceService {
    models_dir: PathBuf,
}

impl VoiceService {
    pub fn new(models_dir: PathBuf) -> Self {
        Self { models_dir }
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
        _: Request<AwaitRequest>,
    ) -> Result<Response<UtteranceText>, Status> {
        Err(Status::unimplemented("AwaitUtterance is not wired yet"))
    }

    async fn speak(&self, _: Request<SpeakRequest>) -> Result<Response<SpeechAudio>, Status> {
        Err(Status::unimplemented("Speak is not wired yet"))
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
