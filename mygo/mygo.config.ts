import { defineConfig } from "mygo-cli";
import pkg from "./package.json" with { type: "json" };

export default defineConfig({
  name: "OSS Studio",
  slug: "oss-studio",
  identifier: "com.ossstudio.desktop",
  version: pkg.version,
  icon: "resources/icon.png",

  devUrl: "http://localhost:1420",
  devCommand: "npm run dev:web",
  buildCommand: "npm run build:web",
  frontendDist: "dist",
  bindings: "src/mygo.ts",
  out: "build",

  updates: {
    publicKey: "wWTfrMM05eAYtnNjtTbb5D+kK7d8kdUzjEmc84kbx28=",
    github: "milesmou/oss-studio",
  },

  macos: process.env.MYGO_MACOS_SIGN_COMMAND
    ? { signCommand: process.env.MYGO_MACOS_SIGN_COMMAND }
    : undefined,
});
