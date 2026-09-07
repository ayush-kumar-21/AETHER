// Codegen runs at build time rather than being committed, which is the Rust
// ecosystem's norm — and protoc is vendored rather than assumed, so a clean
// checkout builds with only a Rust toolchain installed. Go takes the opposite
// route (committed .pb.go) because that is Go's norm. Both satisfy the same
// requirement: no external protoc.
fn main() -> Result<(), Box<dyn std::error::Error>> {
    let protoc = protoc_bin_vendored::protoc_bin_path()?;
    std::env::set_var("PROTOC", protoc);

    tonic_build::configure()
        .build_server(true)
        .build_client(false)
        .compile_protos(&["../../proto/aether_sys.proto"], &["../../proto"])?;

    println!("cargo:rerun-if-changed=../../proto/aether_sys.proto");
    Ok(())
}
