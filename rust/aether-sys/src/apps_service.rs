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

        // Checked once before the loop: under Wayland frontmost() always
        // returns Unsupported, and polling it for the full wait would burn
        // the whole timeout only to report a false "did not come to the
        // front" — the app almost certainly did, there's simply no way to
        // confirm it on this platform.
        if let Err(LaunchError::Unsupported(_)) = self.platform.frontmost() {
            return Ok(Response::new(LaunchResult {
                ok: true,
                detail: format!(
                    "{} was launched (cannot confirm it came to the front on this platform)",
                    req.display_name
                ),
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

        if req.timeout_ms <= 0 {
            let name = self.platform.frontmost()?.unwrap_or_default();
            let folded = fold(&name);
            return Ok(Response::new(WaitResult {
                matched: matches(&folded, &req.folded_name),
                frontmost: Some(FrontmostApp {
                    display_name: name,
                    folded_name: folded,
                }),
            }));
        }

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

#[cfg(test)]
mod tests {
    use super::*;
    use crate::apps::Index;

    /// A Platform stub that reports Unsupported for frontmost, the Wayland
    /// case, and otherwise does nothing real — these tests exercise
    /// apps_service's own logic, not any real platform's.
    struct UnsupportedFrontmost;

    impl Platform for UnsupportedFrontmost {
        fn installed(&self) -> Index {
            Index::default()
        }
        fn launch(&self, _launch_path: &str, _display_name: &str) -> Result<(), LaunchError> {
            Ok(())
        }
        fn open_url(&self, _url: &str, _browser: Option<&str>) -> Result<(), LaunchError> {
            Ok(())
        }
        fn frontmost(&self) -> Result<Option<String>, LaunchError> {
            Err(LaunchError::Unsupported(
                "no active window on Wayland".to_string(),
            ))
        }
    }

    /// Always reports some_app frontmost — used to prove a negative timeout
    /// does not fall into the poll loop.
    struct AlwaysFrontmost;

    impl Platform for AlwaysFrontmost {
        fn installed(&self) -> Index {
            Index::default()
        }
        fn launch(&self, _launch_path: &str, _display_name: &str) -> Result<(), LaunchError> {
            Ok(())
        }
        fn open_url(&self, _url: &str, _browser: Option<&str>) -> Result<(), LaunchError> {
            Ok(())
        }
        fn frontmost(&self) -> Result<Option<String>, LaunchError> {
            Ok(Some("Some App".to_string()))
        }
    }

    #[tokio::test]
    async fn launch_reports_truthful_success_when_frontmost_is_unsupported() {
        // Regression: Launch used to poll frontmost() for the whole wait_ms
        // timeout even when the platform can never answer (Wayland), then
        // claimed the app "did not come to the front" — false, since there is
        // simply no way to check on that platform.
        let service = AppsService {
            platform: Box::new(UnsupportedFrontmost),
        };
        let req = Request::new(LaunchRequest {
            launch_path: "some-app.desktop".to_string(),
            display_name: "Some App".to_string(),
            folded_name: "someapp".to_string(),
            wait_ms: 5000,
        });
        let result = service
            .launch(req)
            .await
            .expect("launch must succeed")
            .into_inner();
        assert!(result.ok, "detail: {}", result.detail);
        assert!(
            result.detail.contains("cannot confirm"),
            "detail should say confirmation isn't possible here: {}",
            result.detail
        );
    }

    #[tokio::test]
    async fn wait_frontmost_with_a_negative_timeout_returns_immediately() {
        // Launch's wait loop already guards wait_ms <= 0; WaitFrontmost did
        // the same unchecked `as u64` cast, turning a negative timeout into
        // an effectively unbounded poll loop.
        let service = AppsService {
            platform: Box::new(AlwaysFrontmost),
        };
        let req = Request::new(WaitRequest {
            folded_name: "somethingelse".to_string(),
            timeout_ms: -1,
        });
        let started = std::time::Instant::now();
        let result = service
            .wait_frontmost(req)
            .await
            .expect("must not error")
            .into_inner();
        assert!(
            started.elapsed() < std::time::Duration::from_millis(200),
            "a non-positive timeout must return immediately, not poll"
        );
        assert!(!result.matched);
    }
}
