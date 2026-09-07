pub mod fold;

pub mod proto {
    tonic::include_proto!("aether.sys.v1");
}

fn main() {
    // Referencing a generated type is what makes this a real compile check.
    let status = proto::HealthStatus {
        version: env!("CARGO_PKG_VERSION").to_string(),
        platform: std::env::consts::OS.to_string(),
    };
    println!("aether-sys {} on {}", status.version, status.platform);
}
