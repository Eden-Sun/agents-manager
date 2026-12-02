//! Development commands for the local stack.

#[cfg(unix)]
mod unix;

#[cfg(unix)]
fn main() {
    unix::main();
}

#[cfg(not(unix))]
fn main() -> std::process::ExitCode {
    eprintln!("unsupported_on_windows: cargo dev and cargo down require Unix");
    std::process::ExitCode::FAILURE
}
