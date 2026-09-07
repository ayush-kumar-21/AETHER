use tonic::{Request, Response, Status};

use crate::apps::{self, LaunchError, Platform};
use crate::fold::{fold, matches};
use crate::proto::apps_server::Apps;
use crate::proto::{
    Empty, FrontmostApp, InstalledApp, InstalledApps, LaunchRequest, LaunchResult, OpenUrlRequest,
    WaitRequest, WaitResult,
};

/// Matches Go's pollInterval. Natively a frontmost check is fractions of a
/// millisecond, so this is pure latency between an application being ready and
/// the plan noticing — about one display frame.
const POLL: std::time::Duration = std::time::Duration::from_millis(15);

pub struct AppsService {
    platform: Box<dyn Platform>,
}

impl AppsService {
    pub fn new() -> Self {
        Self {
            platform: apps::current(),
        }
    }
}

impl Default for AppsService {
    fn default() -> Self {
        Self::new()
    }
}

impl From<LaunchError> for Status {
    fn from(err: LaunchError) -> Status {
        match err {
            LaunchError::NotFound(m) => Status::not_found(m),
            // The setting to open travels in the message, because that is what
            // turns a refusal into something the user can act on.
            LaunchError::Denied(m) => Status::permission_denied(m),
            LaunchError::Unsupported(m) => Status::unimplemented(m),
            LaunchError::Failed(m) => Status::internal(m),
        }
    }
}

#[tonic::async_trait]
impl Apps for AppsService {
    async fn list_installed(&self, _: Request<Empty>) -> Result<Response<InstalledApps>, Status> {
        let apps = self
            .platform
            .installed()
            .apps()
            .into_iter()
            .map(|a| InstalledApp {
                display_name: a.display_name,
                launch_path: a.launch_path,
            })
            .collect();
        Ok(Response::new(InstalledApps { apps }))
    }

    async fn launch(&self, req: Request<LaunchRequest>) -> Result<Response<LaunchResult>, Status> {
        let req = req.into_inner();
        let path = if req.launch_path.is_empty() {
            self.platform
                .installed()
                .get(&fold(&req.display_name))
                .map(str::to_string)
                .ok_or_else(|| Status::not_found("no application by that name"))?
        } else {
            req.launch_path.clone()
        };

        self.platform.launch(&path, &req.display_name)?;

        if req.wait_ms <= 0 {
            return Ok(Response::new(LaunchResult {
                ok: true,
                detail: format!("{} was launched", req.display_name),
            }));
        }

        let deadline =
            std::time::Instant::now() + std::time::Duration::from_millis(req.wait_ms as u64);
        while std::time::Instant::now() < deadline {
            if let Ok(Some(front)) = self.platform.frontmost() {
                if matches(&fold(&front), &req.folded_name) {
                    return Ok(Response::new(LaunchResult {
                        ok: true,
                        detail: format!("{} is now in front", req.display_name),
                    }));
                }
            }
            tokio::time::sleep(POLL).await;
        }

        // Launched but never came forward: a modal on another application can
        // hold focus, and so can a very slow cold start. Reported rather than
        // assumed, because the caller's next step is about to type somewhere.
        Ok(Response::new(LaunchResult {
            ok: false,
            detail: format!(
                "{} was launched but did not come to the front",
                req.display_name
            ),
        }))
    }

    async fn open_url(
        &self,
        req: Request<OpenUrlRequest>,
    ) -> Result<Response<LaunchResult>, Status> {
        let req = req.into_inner();
        let browser =
            (!req.browser_launch_path.is_empty()).then_some(req.browser_launch_path.as_str());
        self.platform.open_url(&req.url, browser)?;
        Ok(Response::new(LaunchResult {
            ok: true,
            detail: format!("opened {}", req.url),
        }))
    }

    async fn frontmost(&self, _: Request<Empty>) -> Result<Response<FrontmostApp>, Status> {
        let name = self.platform.frontmost()?.unwrap_or_default();
        Ok(Response::new(FrontmostApp {
            folded_name: fold(&name),
            display_name: name,
        }))
    }

    async fn wait_frontmost(
        &self,
        req: Request<WaitRequest>,
    ) -> Result<Response<WaitResult>, Status> {
        let req = req.into_inner();
        let deadline =
            std::time::Instant::now() + std::time::Duration::from_millis(req.timeout_ms as u64);
        loop {
            let name = self.platform.frontmost()?.unwrap_or_default();
            let folded = fold(&name);
            if matches(&folded, &req.folded_name) {
                return Ok(Response::new(WaitResult {
                    matched: true,
                    frontmost: Some(FrontmostApp {
                        display_name: name,
                        folded_name: folded,
                    }),
                }));
            }
            if std::time::Instant::now() >= deadline {
                return Ok(Response::new(WaitResult {
                    matched: false,
                    frontmost: Some(FrontmostApp {
                        display_name: name,
                        folded_name: folded,
                    }),
                }));
            }
            tokio::time::sleep(POLL).await;
        }
    }
}
