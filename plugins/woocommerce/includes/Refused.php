<?php
namespace PaymentGatewayWoo;

defined('ABSPATH') || exit;

/** Không cho trả tiếp, kèm lý do nói được với khách. */
class Refused extends \RuntimeException
{
}
