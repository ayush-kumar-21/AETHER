//! The Input service: one RPC per logical action.
//!
//! Deliberately thin. Everything that decides *what* to do stays in Go — this
//! is the actuation end, and a decision made here would be a decision the
//! orchestrator cannot see, log, or stop.

use tonic::{Request, Response, Status};

use crate::input::{self, InputError};
use crate::proto::input_server::Input;
use crate::proto::{
    AccessibilityRequest, AccessibilityStatus, ChordRequest, ClickRequest, CursorPoint, Empty,
    ScrollRequest, TypeRequest,
};

pub struct InputService;

impl From<InputError> for Status {
    fn from(err: InputError) -> Status {
        match err {
            // Unimplemented rather than Internal: the caller can fall back to
            // its own path on this, and must not retry it.
            InputError::Unsupported => Status::unimplemented(err.to_string()),
            InputError::Failed(why) => Status::internal(why),
        }
    }
}

#[tonic::async_trait]
impl Input for InputService {
    async fn type_text(&self, req: Request<TypeRequest>) -> Result<Response<Empty>, Status> {
        input::type_text(&req.into_inner().text)?;
        Ok(Response::new(Empty {}))
    }

    async fn key_chord(&self, req: Request<ChordRequest>) -> Result<Response<Empty>, Status> {
        let req = req.into_inner();
        let keycode = u16::try_from(req.keycode)
            .map_err(|_| Status::invalid_argument("keycode does not fit in a key code"))?;
        input::key_chord(keycode, req.flags)?;
        Ok(Response::new(Empty {}))
    }

    async fn click(&self, req: Request<ClickRequest>) -> Result<Response<Empty>, Status> {
        let req = req.into_inner();
        input::click(req.x, req.y, req.button, req.count)?;
        Ok(Response::new(Empty {}))
    }

    async fn scroll(&self, req: Request<ScrollRequest>) -> Result<Response<Empty>, Status> {
        let req = req.into_inner();
        input::scroll(req.dx, req.dy)?;
        Ok(Response::new(Empty {}))
    }

    async fn move_cursor(&self, req: Request<CursorPoint>) -> Result<Response<Empty>, Status> {
        let at = req.into_inner();
        input::move_cursor(at.x, at.y)?;
        Ok(Response::new(Empty {}))
    }

    async fn cursor_position(&self, _: Request<Empty>) -> Result<Response<CursorPoint>, Status> {
        let (x, y) = input::cursor_position()?;
        Ok(Response::new(CursorPoint { x, y }))
    }

    async fn has_accessibility(
        &self,
        req: Request<AccessibilityRequest>,
    ) -> Result<Response<AccessibilityStatus>, Status> {
        let granted = input::has_accessibility(req.into_inner().prompt)?;
        Ok(Response::new(AccessibilityStatus { granted }))
    }
}
