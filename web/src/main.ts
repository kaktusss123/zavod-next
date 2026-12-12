import { mount, unmount } from "svelte";
import "./app.css";
import OperatorApp from "./OperatorApp.svelte";
import SignIn from "./components/SignIn.svelte";
import { bootstrapOperatorApp } from "./lib/authLink";

const target = document.getElementById("app");
if (!target) {
  throw new Error("Missing #app mount container");
}

let mountedApp: Record<string, unknown> | undefined;

bootstrapOperatorApp({
  hideUi() {
    target.hidden = true;
    if (mountedApp) {
      const app = mountedApp;
      mountedApp = undefined;
      void unmount(app);
    }
    target.replaceChildren();
  },
  mountApp() {
    mountedApp = mount(OperatorApp, { target });
  },
  showError(message) {
    mountedApp = mount(SignIn, { target, props: { message } });
  },
});
