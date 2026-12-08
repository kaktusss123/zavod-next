import { mount } from "svelte";
import "./app.css";
import App from "./App.svelte";
import { confirmOperatorLink } from "./lib/authLink";

const target = document.getElementById("app");
if (!target) {
  throw new Error("Missing #app mount container");
}

void confirmOperatorLink().then((result) => {
  if (result.ok) {
    mount(App, { target });
  } else {
    target.textContent = result.message;
  }
});
