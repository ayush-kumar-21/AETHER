pub mod apps;
pub mod apps_service;
pub mod fold;
pub mod health;
pub mod hotkey;
pub mod runtime;

pub mod proto {
    tonic::include_proto!("aether.sys.v1");
}
