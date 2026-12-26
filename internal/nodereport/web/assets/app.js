// The browser side of the ResMan report: the theme, the charts and the notice about
// a failed refresh. The pages work without it, except for the charts.
(() => {
  "use strict";

  const root = document.documentElement;
  const prefersDark = window.matchMedia("(prefers-color-scheme: dark)");

  const applyTheme = () => {
    root.setAttribute("data-bs-theme", prefersDark.matches ? "dark" : "light");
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
      color: prefersDark.matches ? dark : option.color,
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

  const openDetails = new Set();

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
    }
  };

  const afterSwap = () => {
    for (const id of openDetails) {
      document.getElementById(id)?.setAttribute("open", "");
    }
    openDetails.clear();
    drawNewCharts();
  };

  const showRefreshFailed = (failed) => {
    document.getElementById("refresh-failed").hidden = !failed;
  };

  applyTheme();
  document.addEventListener("DOMContentLoaded", () => {
    if (!window.echarts) {
      return; // The sign-in page has no charts and no refresh.
    }
    drawAllCharts();
    prefersDark.addEventListener("change", drawAllCharts);
    window.addEventListener("resize", resizeCharts);
    document.addEventListener("htmx:before:swap", beforeSwap);
    document.addEventListener("htmx:after:swap", afterSwap);
    document.addEventListener("htmx:after:request", ({ detail }) => showRefreshFailed(detail.ctx.response.status >= 400));
    document.addEventListener("htmx:error", () => showRefreshFailed(true));
  });
  prefersDark.addEventListener("change", applyTheme);
})();
