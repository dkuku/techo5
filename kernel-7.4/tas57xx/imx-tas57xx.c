// SPDX-License-Identifier: GPL-2.0+
/*
 * ASoC machine driver for Aether Cone (i.MX6SL + TAS5731)
 *
 * Ported from stock kernel 3.13 imx-tas57xx.c (Morse Project)
 * to kernel 6.12 ASoC API.
 *
 * This driver:
 *  - Configures AUDMUX port routing via API (not DTS)
 *  - Sets up the DAI link between SSI1 and the TAS57XX codec
 *  - Manages SSI clock enable/disable
 */

#include <linux/module.h>
#include <linux/of.h>
#include <linux/of_platform.h>
#include <linux/i2c.h>
#include <linux/clk.h>
#include <sound/soc.h>

/*
 * AUDMUX defines — we include the dt-bindings header which has the
 * PTCR/PDCR macros, and declare the API prototype directly since
 * imx-audmux.h is not in the kernel's public include path.
 */
#include <dt-bindings/sound/fsl-imx-audmux.h>

extern int imx_audmux_v2_configure_port(unsigned int port,
					 unsigned int ptcr,
					 unsigned int pdcr);

struct imx_tas57xx_data {
	struct snd_soc_dai_link dai;
	struct snd_soc_dai_link_component comp[3]; /* cpu, codec, platform */
	struct snd_soc_card card;
	struct clk *ssi_clk;
	unsigned int clk_frequency;
};

static const struct snd_soc_dapm_widget imx_tas57xx_dapm_widgets[] = {
	SND_SOC_DAPM_SPK("Out L", NULL),
	SND_SOC_DAPM_SPK("Out R", NULL),
	SND_SOC_DAPM_SPK("Out B", NULL),
};

static int audmux_amp_port = -1;
module_param(audmux_amp_port, int, 0444);
MODULE_PARM_DESC(audmux_amp_port, "Override 0-based AUDMUX amp port (default: DT mux-amp-port - 1)");

static int imx_tas57xx_probe(struct platform_device *pdev)
{
	struct device_node *np = pdev->dev.of_node;
	struct device_node *ssi_np = NULL, *codec_np = NULL;
	struct platform_device *ssi_pdev;
	struct i2c_client *codec_dev;
	struct imx_tas57xx_data *data;
	int int_port, amp_port;
	u32 int_ptcr, int_pdcr, amp_ptcr, amp_pdcr;
	int ret;

	ret = of_property_read_u32(np, "mux-int-port", &int_port);
	if (ret) {
		dev_err(&pdev->dev, "mux-int-port missing or invalid\n");
		return ret;
	}
	ret = of_property_read_u32(np, "mux-amp-port", &amp_port);
	if (ret) {
		dev_err(&pdev->dev, "mux-amp-port missing or invalid\n");
		return ret;
	}

	/*
	 * Hardware manual port numbering starts at 1,
	 * AUDMUX API expects 0-based.
	 */
	int_port--;
	if (audmux_amp_port >= 0)
		amp_port = audmux_amp_port;
	else
		amp_port--;

	/*
	 * Golden 3.13.0 register dump (verified live during audible playback):
	 * Port 0 (SSI1): PTCR=0x00000800 (SYN only!) PDCR=0x0000a000 (RXDSEL=5)
	 * Port 5 (AUD6): PTCR=0x84000800 (TFSDIR|TCLKDIR|SYN) PDCR=0x00000000
	 */
	int_ptcr = IMX_AUDMUX_V2_PTCR_SYN;
	int_pdcr = IMX_AUDMUX_V2_PDCR_RXDSEL(amp_port);
	amp_ptcr = IMX_AUDMUX_V2_PTCR_TFSDIR |
		   IMX_AUDMUX_V2_PTCR_TCLKDIR |
		   IMX_AUDMUX_V2_PTCR_TFSEL(int_port) |
		   IMX_AUDMUX_V2_PTCR_TCSEL(int_port) |
		   IMX_AUDMUX_V2_PTCR_SYN;
	amp_pdcr = IMX_AUDMUX_V2_PDCR_RXDSEL(int_port);

	dev_info(&pdev->dev,
		 "AUDMUX: int_port=%d (PTCR=0x%08x PDCR=0x%08x) <-> amp_port=%d (PTCR=0x%08x PDCR=0x%08x)\n",
		 int_port, int_ptcr, int_pdcr, amp_port, amp_ptcr, amp_pdcr);

	ret = imx_audmux_v2_configure_port(int_port, int_ptcr, int_pdcr);
	if (ret) {
		dev_err(&pdev->dev, "audmux internal port setup failed\n");
		return ret;
	}

	ret = imx_audmux_v2_configure_port(amp_port, amp_ptcr, amp_pdcr);
	if (ret) {
		dev_err(&pdev->dev, "audmux amplifier port setup failed\n");
		return ret;
	}

	ssi_np = of_parse_phandle(np, "ssi-controller", 0);
	codec_np = of_parse_phandle(np, "audio-codec", 0);
	if (!ssi_np || !codec_np) {
		dev_err(&pdev->dev, "ssi-controller or audio-codec phandle missing\n");
		ret = -EINVAL;
		goto fail;
	}

	ssi_pdev = of_find_device_by_node(ssi_np);
	if (!ssi_pdev) {
		dev_dbg(&pdev->dev, "failed to find SSI platform device\n");
		ret = -EPROBE_DEFER;
		goto fail;
	}
	put_device(&ssi_pdev->dev);

	codec_dev = of_find_i2c_device_by_node(codec_np);
	if (!codec_dev) {
		dev_dbg(&pdev->dev, "failed to find codec I2C device\n");
		ret = -EPROBE_DEFER;
		goto fail;
	}

	data = devm_kzalloc(&pdev->dev, sizeof(*data), GFP_KERNEL);
	if (!data) {
		ret = -ENOMEM;
		goto put_codec;
	}

	/* Get and enable SSI clock */
	data->ssi_clk = clk_get(&ssi_pdev->dev, NULL);
	if (IS_ERR(data->ssi_clk)) {
		data->ssi_clk = NULL;
		ret = of_property_read_u32(ssi_np, "clock-frequency",
					   &data->clk_frequency);
		if (ret) {
			dev_err(&pdev->dev, "SSI clock-frequency missing\n");
			goto put_codec;
		}
	} else {
		data->clk_frequency = clk_get_rate(data->ssi_clk);
		clk_prepare_enable(data->ssi_clk);
		dev_info(&pdev->dev, "SSI clock: %u Hz\n", data->clk_frequency);
	}

	/* Set up DAI link using component arrays (6.12 API) */
	data->dai.cpus		= &data->comp[0];
	data->dai.codecs	= &data->comp[1];
	data->dai.platforms	= &data->comp[2];
	data->dai.num_cpus	= 1;
	data->dai.num_codecs	= 1;
	data->dai.num_platforms	= 1;

	data->dai.name = "Cone Amplifier";
	data->dai.stream_name = "TAS57XX";
	data->dai.codecs->dai_name = "tas57xx-hifi";
	data->dai.codecs->of_node = codec_np;
	data->dai.cpus->of_node = ssi_np;
	data->dai.platforms->of_node = ssi_np;
	data->dai.dai_fmt = SND_SOC_DAIFMT_I2S |
			    SND_SOC_DAIFMT_NB_NF |
			    SND_SOC_DAIFMT_CBC_CFC;

	/* Card setup */
	data->card.dev = &pdev->dev;
	ret = snd_soc_of_parse_card_name(&data->card, "model");
	if (ret) {
		dev_err(&pdev->dev, "failed to parse card name from DT\n");
		goto clk_fail;
	}
	ret = snd_soc_of_parse_audio_routing(&data->card, "audio-routing");
	if (ret) {
		dev_err(&pdev->dev, "failed to parse audio routing from DT\n");
		goto clk_fail;
	}

	data->card.num_links = 1;
	data->card.owner = THIS_MODULE;
	data->card.dai_link = &data->dai;
	data->card.dapm_widgets = imx_tas57xx_dapm_widgets;
	data->card.num_dapm_widgets = ARRAY_SIZE(imx_tas57xx_dapm_widgets);

	platform_set_drvdata(pdev, &data->card);
	snd_soc_card_set_drvdata(&data->card, data);

	ret = devm_snd_soc_register_card(&pdev->dev, &data->card);
	if (ret) {
		dev_err_probe(&pdev->dev, ret, "snd_soc_register_card failed\n");
		goto clk_fail;
	}

	put_device(&codec_dev->dev);
	of_node_put(ssi_np);
	of_node_put(codec_np);
	return 0;

clk_fail:
	if (data->ssi_clk) {
		clk_disable_unprepare(data->ssi_clk);
		clk_put(data->ssi_clk);
	}
put_codec:
	put_device(&codec_dev->dev);
fail:
	of_node_put(ssi_np);
	of_node_put(codec_np);
	return ret;
}

static void imx_tas57xx_remove(struct platform_device *pdev)
{
	struct snd_soc_card *card = platform_get_drvdata(pdev);
	struct imx_tas57xx_data *data = snd_soc_card_get_drvdata(card);

	if (data->ssi_clk) {
		clk_disable_unprepare(data->ssi_clk);
		clk_put(data->ssi_clk);
	}
}

static const struct of_device_id imx_tas57xx_dt_ids[] = {
	{ .compatible = "ti,imx-audio-tas57xx", },
	{ /* sentinel */ }
};
MODULE_DEVICE_TABLE(of, imx_tas57xx_dt_ids);

static struct platform_driver imx_tas57xx_driver = {
	.driver = {
		.name = "imx-tas57xx",
		.pm = &snd_soc_pm_ops,
		.of_match_table = imx_tas57xx_dt_ids,
	},
	.probe = imx_tas57xx_probe,
	.remove = imx_tas57xx_remove,
};
module_platform_driver(imx_tas57xx_driver);

MODULE_AUTHOR("Ported from Morse Project stock driver");
MODULE_DESCRIPTION("i.MX ASoC machine driver for Aether Cone TAS57XX");
MODULE_LICENSE("GPL v2");
MODULE_ALIAS("platform:imx-tas57xx");
