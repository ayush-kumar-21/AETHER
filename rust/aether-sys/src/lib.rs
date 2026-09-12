pub mod apps;
pub mod apps_service;
pub mod capture;
pub mod fold;
pub mod health;
pub mod hotkey;
pub mod models;
pub mod runtime;
pub mod stt;
pub mod tts;
pub mod voice_service;

pub mod proto {
    tonic::include_proto!("aether.sys.v1");
}
