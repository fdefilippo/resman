// The browser side of the ResMan report: the theme, the charts and the notice about
// a failed refresh. The pages work without it, except for the charts.
(() => {
  "use strict";

  const root = document.documentElement;
  const prefersDark = window.matchMedia("(prefers-color-scheme: dark)");

  // Paper is light.
  let printing = false;
  const isDark = () => prefersDark.matches && !printing;

  const applyTheme = () => {
    root.setAttribute("data-bs-theme", isDark() ? "dark" : "light");
  };

  // Text has the colour of text. Only the lines have the colours of the series.
  const themed = ({ option, dark }) => {
    const style = getComputedStyle(root);
    const text = style.getPropertyValue("--report-chart-text").trim();
    const line = style.getPropertyValue("--report-chart-line").trim();
    const surface = style.getPropertyValue("--report-chart-surface").trim();
    const font = getComputedStyle(document.body).fontFamily;
    const axis = {
      axisLabel: { color: text },
      axisLine: { lineStyle: { color: line } },
      axisTick: { lineStyle: { color: line } },
      splitLine: { lineStyle: { color: line } },
    };
    const withAxis = (one) => ({ ...one, ...axis, axisLabel: { ...one.axisLabel, ...axis.axisLabel } });
    return {
      ...option,
      color: isDark() ? dark : option.color,
      textStyle: { color: text, fontFamily: font },
      legend: { ...option.legend, textStyle: { color: text }, pageTextStyle: { color: text }, pageIconColor: text },
      tooltip: {
        ...option.tooltip,
        backgroundColor: surface,
        borderColor: line,
        textStyle: { color: text, fontFamily: font },
        axisPointer: { lineStyle: { color: text } },
      },
      xAxis: option.xAxis.map(withAxis),
      yAxis: option.yAxis.map(withAxis),
    };
  };

  const chartElements = (parent) => parent.querySelectorAll("[data-chart]");

  const draw = (element) => {
    const data = document.getElementById(element.dataset.chart);
    const chart = echarts.getInstanceByDom(element) ?? echarts.init(element);
    chart.setOption(themed(JSON.parse(data.textContent)), true);
  };

  const drawAllCharts = () => chartElements(document).forEach(draw);

  const drawNewCharts = () => {
    for (const element of chartElements(document)) {
      if (!echarts.getInstanceByDom(element)) {
        draw(element);
      }
    }
  };

  const resizeCharts = () => {
    for (const element of chartElements(document)) {
      echarts.getInstanceByDom(element)?.resize();
    }
  };

  const print = (starts) => {
    printing = starts;
    applyTheme();
    drawAllCharts();
  };

  // What the user did to an element that a refresh replaces, by the id of the element.
  const openDetails = new Set();
  const scrolled = new Map();
  let focused = "";

  // A chart lives on after its element is gone, unless it is disposed of.
  const beforeSwap = ({ detail }) => {
    for (const { target, swapSpec } of detail.tasks) {
      if (!(target instanceof Element) || swapSpec?.style === "none") {
        continue;
      }
      for (const element of chartElements(target)) {
        echarts.getInstanceByDom(element)?.dispose();
      }
      for (const details of target.querySelectorAll("details[open]")) {
        openDetails.add(details.id);
      }
      if (target.contains(document.activeElement)) {
        focused = document.activeElement.id;
      }
      for (const region of target.querySelectorAll(".table-scroll[id]")) {
        scrolled.set(region.id, [region.scrollLeft, region.scrollTop]);
      }
    }
  };

  const afterSwap = () => {
    for (const id of openDetails) {
      document.getElementById(id)?.setAttribute("open", "");
    }
    openDetails.clear();
    for (const [id, [left, top]] of scrolled) {
      document.getElementById(id)?.scrollTo({ left, top, behavior: "instant" });
    }
    scrolled.clear();
    // htmx does this too, but too early for an element in details that were open.
    if (focused && document.activeElement.id !== focused) {
      document.getElementById(focused)?.focus({ preventScroll: true });
    }
    focused = "";
    drawNewCharts();
    announceProblems();
  };

  // A refresh inserts the same message again and again. Only a change is announced.
  const announceProblems = () => {
    const region = document.getElementById("problems");
    const headings = document.querySelectorAll("main section [data-problem] .alert-heading");
    const text = [...headings].map((heading) => heading.textContent).join(". ");
    if (region.textContent !== text) {
      region.textContent = text;
    }
  };

  // The parts of a page refresh on their own, so one that works must not hide the notice
  // about another one.
  const failedParts = new Set();

  const refreshEnded = (part, failed) => {
    if (failed) {
      failedParts.add(part);
    } else {
      failedParts.delete(part);
    }
    document.getElementById("refresh-failed").hidden = failedParts.size === 0;
  };

  applyTheme();
  document.addEventListener("DOMContentLoaded", () => {
    if (!window.echarts) {
      return; // The sign-in page has no charts and no refresh.
    }
    drawAllCharts();
    prefersDark.addEventListener("change", drawAllCharts);
    window.addEventListener("resize", resizeCharts);
    window.addEventListener("beforeprint", () => print(true));
    window.addEventListener("afterprint", () => print(false));
    document.addEventListener("htmx:before:swap", beforeSwap);
    document.addEventListener("htmx:after:swap", afterSwap);
    document.addEventListener("htmx:after:request", ({ detail }) => {
      refreshEnded(detail.ctx.sourceElement.id, detail.ctx.response.status >= 400);
    });
    document.addEventListener("htmx:error", ({ detail }) => {
      if (detail.ctx) { // Otherwise it is not about a request.
        refreshEnded(detail.ctx.sourceElement.id, true);
      }
    });
    announceProblems();
  });
  prefersDark.addEventListener("change", applyTheme);
})();
