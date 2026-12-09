import { Download, ExternalLink } from "lucide-react";
import type { UpdateInfo, UpdateProgress } from "../types";
import { Modal } from "./Modal";

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB"];
  let value = bytes;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit += 1;
  }
  return unit === 0 ? `${Math.round(value)} B` : `${value.toFixed(value >= 10 ? 1 : 2)} ${units[unit]}`;
}

function formatDate(iso: string): string {
  if (!iso) return "";
  const parsed = new Date(iso);
  if (Number.isNaN(parsed.getTime())) return iso;
  return parsed.toLocaleString("zh-CN", {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
  });
}

export function UpdateModal({
  info,
  installing,
  progress,
  error,
  onClose,
  onInstall,
  onCancelInstall,
  onOpenRelease,
}: {
  info: UpdateInfo;
  installing: boolean;
  progress: UpdateProgress | null;
  error: string | null;
  onClose: () => void;
  onInstall: () => void;
  onCancelInstall: () => void;
  onOpenRelease: () => void;
}) {
  const canAutoInstall =
    info.installKind === "mygo" ||
    info.installKind === "replace" ||
    info.installKind === "installer";

  const percent =
    progress && progress.total > 0
      ? Math.min(100, Math.round((progress.downloaded / progress.total) * 100))
      : null;

  const installLabel =
    info.installKind === "installer" ? "下载并运行安装程序" : "立即更新并重启";

  return (
    <Modal
      title="发现新版本"
      subtitle={`v${info.currentVersion} → v${info.latestVersion}${info.publishedAt ? ` · ${formatDate(info.publishedAt)}` : ""}`}
      width={560}
      onClose={installing ? () => undefined : onClose}
      footer={
        <>
          <button
            className="button ghost"
            onClick={onOpenRelease}
            title="在浏览器中打开 GitHub Release 页面"
          >
            <ExternalLink size={14} />
            Release 页面
          </button>
          <div className="footer-summary" />
          {installing ? (
            <button
              className="button danger"
              onClick={onCancelInstall}
              disabled={progress?.stage === "installing" || progress?.stage === "restarting"}
            >
              取消下载
            </button>
          ) : (
            <>
              <button className="button" onClick={onClose}>
                稍后再说
              </button>
              {canAutoInstall && (
                <button className="button accent" onClick={onInstall}>
                  <Download size={14} />
                  {installLabel}
                </button>
              )}
            </>
          )}
        </>
      }
    >
      <div className="update-body">
        <div className="update-meta">
          <span className="update-badge">v{info.currentVersion}</span>
          <span className="update-arrow">→</span>
          <span className="update-badge accent">v{info.latestVersion}</span>
          {info.assetName && (
            <span className="update-asset">
              {info.assetName}
              {info.assetSize > 0 ? `（${formatBytes(info.assetSize)}）` : ""}
            </span>
          )}
        </div>

        <div className="update-notes-box">
          <div className="update-notes-title">{info.releaseName || `v${info.latestVersion}`}</div>
          <pre className="update-notes">
            {info.releaseNotes || "该版本未填写更新说明，可前往 GitHub Release 查看详情。"}
          </pre>
        </div>

        {installing && (
          <div className="update-progress">
            <div className="update-progress-head">
              <span>{progress?.message || "正在准备更新…"}</span>
              <span>
                {progress && progress.total > 0
                  ? `${formatBytes(progress.downloaded)} / ${formatBytes(progress.total)} (${percent}%)`
                  : progress && progress.downloaded > 0
                    ? formatBytes(progress.downloaded)
                    : ""}
              </span>
            </div>
            <div className="progress-track">
              <div
                className="progress-fill"
                style={{ width: `${percent ?? 12}%` }}
              />
            </div>
          </div>
        )}

        {error && <div className="update-error">{error}</div>}
      </div>
    </Modal>
  );
}
