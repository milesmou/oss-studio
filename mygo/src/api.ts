import { Studio } from "./mygo";
import type {
  BucketProfile,
  CopyResult,
  CredentialInput,
  DeleteResult,
  DownloadResult,
  ObjectEntry,
  ObjectListResult,
  OssSettings,
  StoredCredential,
  UpdateInfo,
  UploadResult,
  WorkspaceState,
} from "./types";

export const api = {
  loadWorkspace: () => Studio.loadWorkspace() as Promise<WorkspaceState>,
  saveWorkspace: (state: WorkspaceState) => Studio.saveWorkspace(state),
  loadCredential: (bucketId: string) =>
    Studio.loadCredential(bucketId) as Promise<StoredCredential | null>,
  saveCredential: (bucketId: string, credential: CredentialInput) =>
    Studio.saveCredential(bucketId, credential),
  deleteCredential: (bucketId: string) => Studio.deleteCredential(bucketId),
  listObjects: (bucket: BucketProfile, prefix: string, settings: OssSettings) =>
    Studio.listObjects(bucket, prefix, settings) as Promise<ObjectListResult>,
  listChildFolders: (
    bucket: BucketProfile,
    prefix: string,
    settings: OssSettings,
  ) => Studio.listChildFolders(bucket, prefix, settings),
  createFolder: (bucket: BucketProfile, key: string, settings: OssSettings) =>
    Studio.createFolder(bucket, key, settings),
  uploadPaths: (
    taskId: string,
    bucket: BucketProfile,
    prefix: string,
    paths: string[],
    settings: OssSettings,
  ) =>
    Studio.uploadPaths(
      taskId,
      bucket,
      prefix,
      paths,
      settings,
    ) as Promise<UploadResult>,
  downloadEntries: (
    taskId: string,
    bucket: BucketProfile,
    entries: ObjectEntry[],
    destination: string,
    settings: OssSettings,
  ) =>
    Studio.downloadEntries(
      taskId,
      bucket,
      entries,
      destination,
      settings,
    ) as Promise<DownloadResult>,
  deleteEntries: (
    taskId: string,
    bucket: BucketProfile,
    entries: ObjectEntry[],
    settings: OssSettings,
  ) =>
    Studio.deleteEntries(
      taskId,
      bucket,
      entries,
      settings,
    ) as Promise<DeleteResult>,
  copyEntries: (
    taskId: string,
    bucket: BucketProfile,
    entries: ObjectEntry[],
    targetPrefix: string,
    settings: OssSettings,
  ) =>
    Studio.copyEntries(
      taskId,
      bucket,
      entries,
      targetPrefix,
      settings,
    ) as Promise<CopyResult>,
  moveEntries: (
    taskId: string,
    bucket: BucketProfile,
    entries: ObjectEntry[],
    targetPrefix: string,
    settings: OssSettings,
  ) =>
    Studio.moveEntries(
      taskId,
      bucket,
      entries,
      targetPrefix,
      settings,
    ) as Promise<CopyResult>,
  getTextObject: (
    bucket: BucketProfile,
    key: string,
    maximumBytes: number,
    settings: OssSettings,
  ) => Studio.getTextObject(bucket, key, maximumBytes, settings),
  getObjectBytes: (
    bucket: BucketProfile,
    key: string,
    maximumBytes: number,
    settings: OssSettings,
  ) => Studio.getObjectBytes(bucket, key, maximumBytes, settings),
  putTextObject: (
    bucket: BucketProfile,
    key: string,
    content: string,
    settings: OssSettings,
  ) => Studio.putTextObject(bucket, key, content, settings),
  objectAddress: (bucket: BucketProfile, key: string) =>
    Studio.objectAddress(bucket, key),
  cancelTask: (taskId: string) => Studio.cancelTask(taskId),
  pickUploadFiles: (title: string) => Studio.pickUploadFiles(title),
  pickUploadFolders: (title: string) => Studio.pickUploadFolders(title),
  pickDownloadFile: (title: string, defaultName: string) =>
    Studio.pickDownloadFile(title, defaultName),
  pickDownloadDirectory: (title: string) => Studio.pickDownloadDirectory(title),
  writeClipboardText: (text: string) => Studio.writeClipboardText(text),
  setThemeMode: (mode: string) => Studio.setThemeMode(mode),
  appVersion: () => Studio.appVersion(),
  checkForUpdates: () => Studio.checkForUpdates() as Promise<UpdateInfo>,
  installUpdate: () => Studio.installUpdate(),
  cancelUpdate: () => Studio.cancelUpdate(),
  openReleasePage: (releaseUrl: string) => Studio.openReleasePage(releaseUrl),
};

export function settingsFromWorkspace(
  workspace: WorkspaceState,
): OssSettings {
  return {
    uploadConcurrency: workspace.UploadConcurrency,
    downloadConcurrency: workspace.DownloadConcurrency,
    requestTimeoutSeconds: workspace.RequestTimeoutSeconds,
    retryCount: workspace.RetryCount,
  };
}
